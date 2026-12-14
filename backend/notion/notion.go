// Package notion provides an rclone backend that stores files as attachments
// on Notion pages.
//
// The mapping is:
//
//	page configured as root_page  -> the root directory
//	child page                    -> a sub directory (the page title is its name)
//	file/image/video/audio/pdf
//	block holding a Notion hosted
//	file, directly on a page      -> a file
//
// Anything else on a page (text, external links, databases, blocks nested
// inside other blocks) is left alone and is not visible through rclone.
//
// Notion shows its own version of a file name (spaces become underscores, for
// instance) and its API returns no size, modification time or checksum for an
// attachment. The backend therefore writes a caption under every file it
// attaches,
//
//	<name> · <size> bytes · <modification time, UTC> · md5 <checksum>
//
// and reads them back from it. Renaming a file on its page and changing its
// time rewrite the caption; moving a directory moves its page.
package notion

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/rclone/rclone/backend/overview"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/configstruct"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/fs/fshttp"
	"github.com/rclone/rclone/fs/hash"
	"github.com/rclone/rclone/lib/dircache"
	"github.com/rclone/rclone/lib/encoder"
	"github.com/rclone/rclone/lib/pacer"
	"github.com/rclone/rclone/lib/rest"
)

const (
	defaultAPIURL  = "https://api.notion.com"
	defaultVersion = "2026-03-11"

	// Notion allows about three requests a second for one connection.
	defaultMinSleep = 340 * time.Millisecond
	maxSleep        = 30 * time.Second
	decayConstant   = 2

	// Signed download URLs are served by the file store, not by the API.
	downloadMinSleep = 10 * time.Millisecond
	downloadMaxSleep = 5 * time.Second

	// Files up to this many bytes are sent in one request. The documentation
	// gives the limit both as "20MB" and as "20 MiB"; the smaller one is used.
	singlePartMax = 20_000_000
	// Every part of a multi part upload except the last must be 5 to 20 MiB.
	minChunkSize     = 5 * fs.Mebi
	maxChunkSize     = 19 * fs.Mebi
	defaultChunkSize = 10 * fs.Mebi
	maxParts         = 10000

	fileNameMaxBytes  = 900  // file name accepted when an upload is created
	shownNameMaxUnits = 100  // name of a file block, when it is changed
	richTextMaxUnits  = 2000 // UTF-16 code units in one rich text item
)

// Register with Fs
func init() {
	fs.Register(&fs.RegInfo{
		Name:        "notion",
		Description: "Notion pages (files stored as attachments)",
		NewFs:       NewFs,
		CommandHelp: commandHelp,
		Overview:    &overview.BackendConfig{Backend: "notion", Name: "Notion"},
		Options: []fs.Option{{
			Name: "token_file",
			Help: "Path of a text file that holds the Notion API token and nothing else.\n\n" +
				"Put the full path of the file here, not the token itself, for example\n" +
				"C:\\Users\\me\\notion_token.txt. Quotes around the path are removed.\n" +
				"Recommended: the token then appears neither in the rclone config file\n" +
				"nor on the screen. Leave empty to type the token itself in the next\n" +
				"option, which also says where to get a token.",
			Sensitive: true,
		}, {
			Name: "token",
			Help: "Notion API token, typed in here instead of giving token_file.\n\n" +
				"Leave empty if token_file is set. A token is issued on one of these pages:\n" +
				"- Connection token (recommended: it reaches only the pages shared with it)\n" +
				"  https://app.notion.com/developers/connections\n" +
				"  Open the connection, Configuration tab, copy the API token. Then add the\n" +
				"  connection to the page to use: page menu (...), Connections.\n" +
				"- Personal access token (it reaches every page you can see)\n" +
				"  https://www.notion.so/developers/tokens\n" +
				"  New token, then copy it: it is shown only once.\n" +
				"A token typed here is kept in the rclone config file as plain text.",
			Sensitive: true,
		}, {
			Name: "root_page",
			Help: "URL or ID of the Notion page that is the top level directory.\n\n" +
				"Copy it with \"Copy link\" in the page menu. nclone never moves this page\n" +
				"itself to the trash.",
			Required:  true,
			Sensitive: true,
		}, {
			Name: "chunk_size",
			Help: "Size of the parts used for files that are sent in several parts.\n\n" +
				"Must be between 5Mi and 19Mi. One part is held in memory for each\n" +
				"transfer.",
			Default:  defaultChunkSize,
			Advanced: true,
		}, {
			Name: "upload_cutoff",
			Help: "Files larger than this are sent in several parts.\n\n" +
				"Notion accepts at most 20 MB in a single request, which is the default\n" +
				"and the maximum. A file up to this size is held in memory while it is\n" +
				"sent.",
			Default:  fs.SizeSuffix(singlePartMax),
			Advanced: true,
		}, {
			Name:     "api_url",
			Help:     "Base URL of the Notion API.\n\nOnly useful for testing against a different server.",
			Default:  defaultAPIURL,
			Advanced: true,
		}, {
			Name:     "notion_version",
			Help:     "Value of the Notion-Version header.",
			Default:  defaultVersion,
			Advanced: true,
		}, {
			Name:     "min_sleep",
			Help:     "Minimum time between API requests.\n\nNotion allows an average of three requests per second.",
			Default:  fs.Duration(defaultMinSleep),
			Advanced: true,
		}, {
			Name:     config.ConfigEncoding,
			Help:     config.ConfigEncodingHelp,
			Advanced: true,
			// Notion text can hold any printable character, "/" included.
			// Control characters, surrounding spaces and bytes that are not
			// valid UTF-8 are replaced, because JSON and Notion's own editing
			// do not keep them reliably.
			Default: encoder.EncodeCtl |
				encoder.EncodeDel |
				encoder.EncodeLeftSpace |
				encoder.EncodeRightSpace |
				encoder.EncodeInvalidUtf8,
		}},
	})
}

// Options defines the configuration for this backend
type Options struct {
	Token         string               `config:"token"`
	TokenFile     string               `config:"token_file"`
	RootPage      string               `config:"root_page"`
	ChunkSize     fs.SizeSuffix        `config:"chunk_size"`
	UploadCutoff  fs.SizeSuffix        `config:"upload_cutoff"`
	APIURL        string               `config:"api_url"`
	NotionVersion string               `config:"notion_version"`
	MinSleep      fs.Duration          `config:"min_sleep"`
	Enc           encoder.MultiEncoder `config:"encoding"`
}

// Fs represents a Notion page tree
type Fs struct {
	name       string             // name of this remote
	root       string             // the path we are working on, without leading or trailing slashes
	opt        Options            // parsed options
	features   *fs.Features       // optional features
	srv        *rest.Client       // API connection (sends the token)
	plain      *http.Client       // for signed download URLs (never sends the token)
	pacer      *fs.Pacer          // paces API calls
	dlPacer    *fs.Pacer          // paces and retries downloads
	rootPageID string             // ID of the page configured as root_page
	dirCache   *dircache.DirCache // maps directories to page IDs

	secrets   [][]byte // the token as it could appear in a file: never uploaded
	tokenFile string   // where the token was read from, "" if it was typed in

	attachMu sync.Mutex // one attach at a time: appends to a page do not overlap

	limitMu     sync.Mutex
	limitKnown  bool
	uploadLimit int64 // largest file the workspace accepts, 0 if not reported
}

// Object describes one attachment on a page
type Object struct {
	fs      *Fs
	remote  string
	id      string    // ID of the block holding the file
	kind    string    // type of that block: file, image, video, audio or pdf
	name    string    // the name as kept in the caption, "" without one
	size    int64     // -1 if the attachment carries no size
	modTime time.Time // from the caption, or the time the block was made
	md5     string    // MD5 checksum from the caption, "" if it has none
	hasMeta bool      // name, size and time come from a caption written by this backend

	urlMu     sync.Mutex
	url       string    // signed download URL
	urlExpiry time.Time // zero if unknown
}

// readTokenFile returns the token kept in a file. Editors on Windows save
// text as UTF-8 with a byte order mark or as UTF-16, so those are understood.
//
// The value of token_file is shown in messages only when it cannot be a token:
// a token put in token_file by mistake must not be printed.
func readTokenFile(value string) (string, error) {
	name := unquote(strings.TrimSpace(value))
	if looksLikeToken(name) {
		return "", errors.New("notion: token_file must be the path of a text file that holds the token, " +
			"but it is set to what looks like the token itself (not shown): " +
			"put the token in a text file and set token_file to the full path of that file")
	}
	data, err := os.ReadFile(name)
	if err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err // the path is added below, through shown
		}
		hint := ""
		if errors.Is(err, os.ErrNotExist) {
			if _, statErr := os.Stat(name + ".txt"); statErr == nil {
				hint = " (a file with one more \".txt\" at the end exists: Windows may be hiding the extension, rename it)"
			} else if !filepath.IsAbs(name) {
				hint = " (this is not a full path, so the file was looked for in the current folder: use the full path)"
			}
		}
		return "", fmt.Errorf("notion: can't read token_file %s: %w%s", shown(name), err, hint)
	}
	if len(data) > 4096 {
		return "", errors.New("notion: token_file is too large to hold just a token")
	}
	token := unquote(strings.TrimSpace(decodeText(data)))
	if token == "" {
		return "", errors.New("notion: token_file is empty")
	}
	return token, nil
}

// unquote removes the quotes around a value: "Copy as path" in Windows
// Explorer puts them around a path, and an rclone config prompt keeps quotes
// that are typed or pasted.
func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

// decodeText turns the bytes of a small text file into a string.
func decodeText(data []byte) string {
	wide := func(data []byte, order binary.ByteOrder) string {
		units := make([]uint16, len(data)/2)
		for i := range units {
			units[i] = order.Uint16(data[2*i:])
		}
		return string(utf16.Decode(units))
	}
	switch {
	case bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}):
		return string(data[3:])
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}):
		return wide(data[2:], binary.LittleEndian)
	case bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		return wide(data[2:], binary.BigEndian)
	case len(data) >= 2 && len(data)%2 == 0 && data[0] != 0 && data[1] == 0:
		return wide(data, binary.LittleEndian) // UTF-16 without a byte order mark
	case len(data) >= 2 && len(data)%2 == 0 && data[0] == 0 && data[1] != 0:
		return wide(data, binary.BigEndian)
	}
	return string(data)
}

// tokenForms returns the token in the encodings a text file could hold it in.
// A file that contains one of them is never uploaded.
func tokenForms(token string) [][]byte {
	units := utf16.Encode([]rune(token))
	little, big := make([]byte, 2*len(units)), make([]byte, 2*len(units))
	for i, unit := range units {
		binary.LittleEndian.PutUint16(little[2*i:], unit)
		binary.BigEndian.PutUint16(big[2*i:], unit)
	}
	return [][]byte{[]byte(token), little, big}
}

// checkToken rejects values that cannot be a token without ever echoing them.
func checkToken(token string) error {
	if token == "" {
		return errors.New("notion: no token is set: set token_file (recommended) or token")
	}
	for _, r := range token {
		if r <= ' ' || r > '~' {
			return errors.New("notion: token contains spaces or characters that cannot be part of a token: paste only the token itself")
		}
	}
	if strings.ContainsAny(token, `/\`) || strings.HasSuffix(strings.ToLower(token), ".txt") {
		return errors.New("notion: the token looks like a file path: a path belongs in token_file, and that file holds the token itself")
	}
	return nil
}

func checkChunkSize(cs fs.SizeSuffix) error {
	if cs < minChunkSize || cs > maxChunkSize {
		return fmt.Errorf("notion: chunk_size %v is out of range: it must be between %v and %v", cs, minChunkSize, maxChunkSize)
	}
	return nil
}

func checkUploadCutoff(cutoff fs.SizeSuffix) error {
	if cutoff < 1 || cutoff > singlePartMax {
		return fmt.Errorf("notion: upload_cutoff %v is out of range: it must be between 1 and %v", cutoff, fs.SizeSuffix(singlePartMax))
	}
	return nil
}

// NewFs constructs an Fs from the path, remote:path
func NewFs(ctx context.Context, name, root string, m configmap.Mapper) (fs.Fs, error) {
	opt := new(Options)
	if err := configstruct.Set(m, opt); err != nil {
		return nil, err
	}
	// Values typed at an rclone config prompt are stored as typed, quotes
	// included, so quotes around them are removed here.
	token := unquote(strings.TrimSpace(opt.Token))
	tokenFile := unquote(strings.TrimSpace(opt.TokenFile))
	if tokenFile != "" {
		if token != "" {
			return nil, errors.New("notion: both token and token_file are set: use one of them")
		}
		var err error
		if token, err = readTokenFile(tokenFile); err != nil {
			return nil, err
		}
	}
	opt.Token = "" // not needed again, and not kept where it could be printed
	if err := checkToken(token); err != nil {
		return nil, err
	}
	rootPageID, err := parsePageID(opt.RootPage)
	if err != nil {
		return nil, fmt.Errorf("notion: %w", err)
	}
	if err := checkChunkSize(opt.ChunkSize); err != nil {
		return nil, err
	}
	if err := checkUploadCutoff(opt.UploadCutoff); err != nil {
		return nil, err
	}
	apiURL := strings.TrimRight(strings.TrimSpace(opt.APIURL), "/")
	if parsed, err := url.Parse(apiURL); err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return nil, fmt.Errorf("notion: api_url %s is not an http(s) URL", shown(opt.APIURL))
	}
	if opt.NotionVersion == "" {
		opt.NotionVersion = defaultVersion
	}
	minSleep := time.Duration(opt.MinSleep)
	if minSleep < 0 {
		minSleep = 0
	}

	root = strings.Trim(root, "/")
	client := fshttp.NewClient(ctx)
	f := &Fs{
		name:       name,
		root:       root,
		opt:        *opt,
		srv:        rest.NewClient(client).SetRoot(apiURL).SetErrorHandler(errorHandler),
		plain:      client,
		pacer:      fs.NewPacer(ctx, pacer.NewDefault(pacer.MinSleep(minSleep), pacer.MaxSleep(maxSleep), pacer.DecayConstant(decayConstant))),
		dlPacer:    fs.NewPacer(ctx, pacer.NewDefault(pacer.MinSleep(downloadMinSleep), pacer.MaxSleep(downloadMaxSleep), pacer.DecayConstant(decayConstant))),
		rootPageID: rootPageID,
		secrets:    tokenForms(token),
		tokenFile:  tokenFile,
	}
	f.srv.SetHeader("Authorization", "Bearer "+token)
	f.srv.SetHeader("Notion-Version", opt.NotionVersion)
	f.features = (&fs.Features{
		CanHaveEmptyDirectories: true,
		DuplicateFiles:          true,
	}).Fill(ctx, f)
	f.dirCache = dircache.New(root, rootPageID, f)

	// Find the directory the remote points at.
	err = f.dirCache.FindRoot(ctx, false)
	if err == nil {
		return f, nil
	}
	if !errors.Is(err, fs.ErrorDirNotFound) {
		return nil, f.explain(err)
	}
	// It does not exist as a directory: it may be a file, or not exist yet.
	parentRoot, leaf := dircache.SplitPath(root)
	parentCache := dircache.New(parentRoot, rootPageID, f)
	if err := parentCache.FindRoot(ctx, false); err != nil {
		if errors.Is(err, fs.ErrorDirNotFound) {
			return f, nil // no parent either: a directory that is yet to be made
		}
		return nil, f.explain(err)
	}
	parentID, err := parentCache.RootID(ctx, false)
	if err != nil {
		return nil, f.explain(err)
	}
	_, err = f.findObject(ctx, parentID, "", leaf)
	switch {
	case err == nil:
		// The remote points at a file: return an Fs for its directory.
		f.root = parentRoot
		f.dirCache = parentCache
		return f, fs.ErrorIsFile
	case errors.Is(err, fs.ErrorObjectNotFound), errors.Is(err, fs.ErrorIsDir):
		return f, nil
	default:
		return nil, f.explain(err)
	}
}

// explain adds a hint to the errors people meet first.
func (f *Fs) explain(err error) error {
	switch {
	case isStatus(err, http.StatusUnauthorized):
		return fmt.Errorf("notion: %w%s", err, f.tokenHint())
	case isStatus(err, http.StatusNotFound):
		return fmt.Errorf("notion: %w (is the page shared with the connection? open the page menu, Connections, and add it)", err)
	case isStatus(err, http.StatusForbidden):
		return fmt.Errorf("notion: %w (the connection lacks a capability: it needs read, update and insert content)", err)
	}
	return err
}

// Name of the remote (as passed into NewFs)
func (f *Fs) Name() string { return f.name }

// Root of the remote (as passed into NewFs)
func (f *Fs) Root() string { return f.root }

// String converts this Fs to a string
func (f *Fs) String() string {
	return fmt.Sprintf("notion page %s path %q", f.rootPageID, f.root)
}

// Features returns the optional features of this Fs
func (f *Fs) Features() *fs.Features { return f.features }

// Precision of the modification times: they are kept to the second.
func (f *Fs) Precision() time.Duration { return time.Second }

// Hashes returns the supported hash sets. Notion provides none: the MD5
// checksum is the one nclone works out while uploading and keeps in the
// caption.
func (f *Fs) Hashes() hash.Set { return hash.Set(hash.MD5) }

// DirCacheFlush resets the directory cache
func (f *Fs) DirCacheFlush() { f.dirCache.ResetRoot() }

// SetUploadChunkSize changes the part size (used by the tests)
func (f *Fs) SetUploadChunkSize(cs fs.SizeSuffix) (old fs.SizeSuffix, err error) {
	if err = checkChunkSize(cs); err == nil {
		old, f.opt.ChunkSize = f.opt.ChunkSize, cs
	}
	return old, err
}

// SetUploadCutoff changes the size above which several parts are used (used by the tests)
func (f *Fs) SetUploadCutoff(cutoff fs.SizeSuffix) (old fs.SizeSuffix, err error) {
	if err = checkUploadCutoff(cutoff); err == nil {
		old, f.opt.UploadCutoff = f.opt.UploadCutoff, cutoff
	}
	return old, err
}

// ---------------------------------------------------------------------------
// Directories
// ---------------------------------------------------------------------------

// FindLeaf finds the child page called leaf in the page pathID.
//
// If several child pages share the title, the first one on the page is used.
func (f *Fs) FindLeaf(ctx context.Context, pathID, leaf string) (pathIDOut string, found bool, err error) {
	blocks, err := f.listChildren(ctx, pathID)
	if err != nil {
		return "", false, err
	}
	for i := range blocks {
		if b := &blocks[i]; b.Type == "child_page" && b.ChildPage != nil {
			if f.opt.Enc.ToStandardName(b.ChildPage.Title) == leaf {
				return b.ID, true, nil
			}
		}
	}
	return "", false, nil
}

// CreateDir makes a child page called leaf in the page pathID.
func (f *Fs) CreateDir(ctx context.Context, pathID, leaf string) (newID string, err error) {
	title := f.opt.Enc.FromStandardName(leaf)
	if utf16Len(title) > richTextMaxUnits {
		return "", fserrors.NoRetryError(fmt.Errorf("directory name is too long for a Notion page title (%d characters at most)", richTextMaxUnits))
	}
	newID, err = f.createChildPage(ctx, pathID, title)
	var unknown *errUnknownOutcome
	if errors.As(err, &unknown) {
		// Find out whether the page was made before giving up. It is not
		// made a second time here: a page that exists but is not listed yet
		// would end up twice.
		if id, found, findErr := f.FindLeaf(ctx, pathID, leaf); findErr == nil && found {
			return id, nil
		}
		return "", fserrors.RetryError(err)
	}
	if err != nil {
		return "", f.explain(err)
	}
	if newID == "" {
		return "", errors.New("notion created a page but returned no ID")
	}
	return newID, nil
}

// Mkdir makes the directory (and its parents) if they do not exist
func (f *Fs) Mkdir(ctx context.Context, dir string) error {
	_, err := f.dirCache.FindDir(ctx, dir, true)
	return err
}

// Rmdir moves the page of an empty directory to the trash.
//
// A page counts as empty only when it has no blocks at all, so a page with
// notes on it is never removed by rclone. The page configured as root_page is
// never removed either.
func (f *Fs) Rmdir(ctx context.Context, dir string) error {
	dirID, err := f.dirCache.FindDir(ctx, dir, false)
	if err != nil {
		return err
	}
	if dirID == f.rootPageID {
		return fserrors.NoRetryError(errors.New("notion: the page configured as root_page is not removed by nclone"))
	}
	blocks, err := f.listChildren(ctx, dirID)
	if err != nil {
		if isStatus(err, http.StatusNotFound) {
			f.dirCache.FlushDir(dir)
			return fs.ErrorDirNotFound
		}
		return err
	}
	if len(blocks) > 0 {
		return fs.ErrorDirectoryNotEmpty
	}
	if err := f.trashBlock(ctx, dirID); err != nil {
		return f.explain(err)
	}
	f.dirCache.FlushDir(dir)
	return nil
}

// ---------------------------------------------------------------------------
// Listing
// ---------------------------------------------------------------------------

// objectFromBlock turns a block into an Object, or returns nil if the block
// is not a file stored by Notion.
func (f *Fs) objectFromBlock(dir string, b *block) *Object {
	att := b.attachment()
	if att == nil || att.Type != "file" || att.File == nil {
		return nil // not a file, or a link to a file kept elsewhere
	}
	o := &Object{
		fs:        f,
		id:        b.ID,
		kind:      b.Type,
		size:      -1,
		modTime:   parseTime(b.CreatedTime),
		url:       att.File.URL,
		urlExpiry: parseTime(att.File.ExpiryTime),
	}
	name := ""
	if info := parseCaption(plainText(att.Caption)); info.hasMeta {
		name, o.size, o.modTime, o.md5, o.hasMeta = info.name, info.size, info.modTime, info.md5, true
		o.name = name
	} else if name = att.Name; name == "" {
		name = nameFromURL(att.File.URL)
	}
	leaf := f.opt.Enc.ToStandardName(name)
	if leaf == "" {
		return nil
	}
	o.remote = path.Join(dir, leaf)
	return o
}

// List the objects and directories in dir into entries.
//
// Attachments that share a name are all returned, in page order.
func (f *Fs) List(ctx context.Context, dir string) (entries fs.DirEntries, err error) {
	dirID, err := f.dirCache.FindDir(ctx, dir, false)
	if err != nil {
		return nil, err
	}
	blocks, err := f.listChildren(ctx, dirID)
	if err != nil {
		if isStatus(err, http.StatusNotFound) && dirID != f.rootPageID {
			f.dirCache.FlushDir(dir)
			return nil, fs.ErrorDirNotFound
		}
		return nil, f.explain(err)
	}
	seenDirs := map[string]bool{}
	for i := range blocks {
		b := &blocks[i]
		if b.Type == "child_page" && b.ChildPage != nil {
			leaf := f.opt.Enc.ToStandardName(b.ChildPage.Title)
			if leaf == "" {
				continue // an untitled page has no name to address it by
			}
			if seenDirs[leaf] {
				fs.Logf(f, "Several pages are called %q in %q: only the first one is used", leaf, dir)
				continue
			}
			seenDirs[leaf] = true
			remote := path.Join(dir, leaf)
			f.dirCache.Put(remote, b.ID)
			entries = append(entries, fs.NewDir(remote, parseTime(b.LastEditedTime)).SetID(b.ID))
			continue
		}
		if o := f.objectFromBlock(dir, b); o != nil {
			entries = append(entries, o)
		}
	}
	return entries, nil
}

// findObject looks for the attachment called leaf on the page dirID. dir is
// the path of that page relative to the root of the Fs.
//
// If several attachments share the name, the first one on the page is used.
func (f *Fs) findObject(ctx context.Context, dirID, dir, leaf string) (*Object, error) {
	blocks, err := f.listChildren(ctx, dirID)
	if err != nil {
		if isStatus(err, http.StatusNotFound) && dirID != f.rootPageID {
			return nil, fs.ErrorObjectNotFound
		}
		return nil, f.explain(err)
	}
	remote := path.Join(dir, leaf)
	isDir := false
	for i := range blocks {
		b := &blocks[i]
		if b.Type == "child_page" && b.ChildPage != nil {
			if f.opt.Enc.ToStandardName(b.ChildPage.Title) == leaf {
				isDir = true
			}
			continue
		}
		if o := f.objectFromBlock(dir, b); o != nil && o.remote == remote {
			return o, nil
		}
	}
	if isDir {
		return nil, fs.ErrorIsDir
	}
	return nil, fs.ErrorObjectNotFound
}

// NewObject finds the Object at remote. If it can't be found it returns the
// error fs.ErrorObjectNotFound.
func (f *Fs) NewObject(ctx context.Context, remote string) (fs.Object, error) {
	o, err := f.newObject(ctx, remote)
	if err != nil {
		return nil, err
	}
	return o, nil
}

func (f *Fs) newObject(ctx context.Context, remote string) (*Object, error) {
	leaf, dirID, err := f.dirCache.FindPath(ctx, remote, false)
	if err != nil {
		if errors.Is(err, fs.ErrorDirNotFound) {
			return nil, fs.ErrorObjectNotFound
		}
		return nil, err
	}
	dir, _ := dircache.SplitPath(remote)
	return f.findObject(ctx, dirID, dir, leaf)
}

// ---------------------------------------------------------------------------
// Writing
// ---------------------------------------------------------------------------

// Put uploads the object. An attachment that already has the name is replaced.
//
// A source of unknown size is first copied to a temporary file, because the
// number of parts has to be stated before any data is sent. PutStream is not
// offered: Notion cannot hold an empty file, and rclone expects a backend
// with PutStream to accept an empty stream. rclone spools streams itself for
// backends without it.
func (f *Fs) Put(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) (fs.Object, error) {
	existing, err := f.newObject(ctx, src.Remote())
	switch {
	case err == nil:
		if err := existing.Update(ctx, in, src, options...); err != nil {
			return nil, err
		}
		return existing, nil
	case errors.Is(err, fs.ErrorObjectNotFound), errors.Is(err, fs.ErrorIsDir):
		o, err := f.putNew(ctx, in, src.Remote(), src.Size(), src.ModTime(ctx))
		if err != nil {
			return nil, err
		}
		return o, nil
	default:
		return nil, err
	}
}

// ---------------------------------------------------------------------------
// Moving without sending the data again
// ---------------------------------------------------------------------------

// sameConnection reports whether other reaches Notion with the same token, so
// that what one of them found can be changed through the other.
func (f *Fs) sameConnection(other *Fs) bool {
	return other != nil && other.opt.APIURL == f.opt.APIURL && other.rootPageID == f.rootPageID &&
		len(other.secrets) > 0 && len(f.secrets) > 0 && bytes.Equal(other.secrets[0], f.secrets[0])
}

// shownFileName is the name Notion shows on a file block, which may be at most
// 100 characters long and may not contain path separators.
func shownFileName(name string) string {
	name = strings.NewReplacer("/", "_", `\`, "_").Replace(name)
	return truncateUnits(name, shownNameMaxUnits)
}

// Move renames a file that stays on the same page, without sending it again:
// its caption, and the name Notion shows, are rewritten.
//
// Notion has no way to move a block to another page, so a file that changes
// directory is copied and then deleted by rclone, as is an attachment
// without a caption written by nclone, whose caption may be a person's text.
func (f *Fs) Move(ctx context.Context, src fs.Object, remote string) (fs.Object, error) {
	srcObj, ok := src.(*Object)
	if !ok || !srcObj.hasMeta || !f.sameConnection(srcObj.fs) {
		return nil, fs.ErrorCantMove
	}
	srcDir, _ := dircache.SplitPath(srcObj.remote)
	srcDirID, err := srcObj.fs.dirCache.FindDir(ctx, srcDir, false)
	if err != nil {
		return nil, err
	}
	leaf, dstDirID, err := f.dirCache.FindPath(ctx, remote, false)
	if errors.Is(err, fs.ErrorDirNotFound) {
		return nil, fs.ErrorCantMove // a page that does not exist yet is another page
	}
	if err != nil {
		return nil, err
	}
	if dstDirID != srcDirID {
		return nil, fs.ErrorCantMove
	}
	name := f.opt.Enc.FromStandardName(leaf)
	md5sum := srcObj.md5
	caption := formatCaption(name, srcObj.size, srcObj.modTime, md5sum)
	if utf16Len(caption) > richTextMaxUnits {
		md5sum = ""
		caption = formatCaption(name, srcObj.size, srcObj.modTime, md5sum)
	}
	if utf16Len(caption) > richTextMaxUnits {
		return nil, fserrors.NoRetryError(errors.New("file name is too long to be kept in a Notion caption"))
	}
	b, err := f.updateAttachment(ctx, srcObj.id, srcObj.kind, caption, shownFileName(name))
	if isStatus(err, http.StatusBadRequest) && srcObj.kind == "file" {
		// The caption is what names the file for nclone; the name Notion
		// shows is a nicety, and its rules are not all documented.
		fs.Debugf(srcObj, "Notion refused the new shown name, renaming through the caption only: %v", err)
		b, err = f.updateAttachment(ctx, srcObj.id, srcObj.kind, caption, "")
	}
	if err != nil {
		return nil, f.explain(err)
	}
	dst := &Object{
		fs:      f,
		remote:  remote,
		id:      srcObj.id,
		kind:    srcObj.kind,
		name:    name,
		size:    srcObj.size,
		modTime: srcObj.modTime,
		md5:     md5sum,
		hasMeta: true,
	}
	if att := b.attachment(); att != nil && att.Type == "file" && att.File != nil && att.File.URL != "" {
		dst.url, dst.urlExpiry = att.File.URL, parseTime(att.File.ExpiryTime)
	}
	return dst, nil
}

// DirMove moves a directory without sending its files again: its page is
// moved under the new parent page and given the new title.
//
// If it isn't possible then return fs.ErrorCantDirMove
//
// If destination exists then return fs.ErrorDirExists
func (f *Fs) DirMove(ctx context.Context, src fs.Fs, srcRemote, dstRemote string) error {
	srcFs, ok := src.(*Fs)
	if !ok || !f.sameConnection(srcFs) {
		return fs.ErrorCantDirMove
	}
	srcPath, dstPath := path.Join(srcFs.root, srcRemote), path.Join(f.root, dstRemote)
	switch {
	case srcPath == "":
		return fs.ErrorCantDirMove // the page configured as root_page stays where it is
	case dstPath == "" || dstPath == srcPath:
		return fs.ErrorDirExists
	case strings.HasPrefix(dstPath, srcPath+"/"):
		return fs.ErrorCantDirMove // into itself: rclone reports the overlap
	}
	srcID, srcParentID, srcLeaf, dstParentID, dstLeaf, err := f.dirCache.DirMove(ctx, srcFs.dirCache, srcFs.root, srcRemote, f.root, dstRemote)
	if err != nil {
		return f.explain(err)
	}
	if srcID == f.rootPageID {
		return fs.ErrorCantDirMove
	}
	title := f.opt.Enc.FromStandardName(dstLeaf)
	if utf16Len(title) > richTextMaxUnits {
		return fserrors.NoRetryError(fmt.Errorf("directory name is too long for a Notion page title (%d characters at most)", richTextMaxUnits))
	}
	moved := false
	if dstParentID != srcParentID {
		if err := f.movePage(ctx, srcID, dstParentID); err != nil {
			srcFs.dirCache.FlushDir(srcRemote) // after some errors it is not known where the page is
			return f.explain(err)
		}
		moved = true
	}
	if dstLeaf != srcLeaf {
		if err := f.setPageTitle(ctx, srcID, title); err != nil {
			err = f.explain(err)
			if moved {
				// Put it back, so that the directory is either moved and
				// renamed or not touched at all.
				if backErr := f.movePage(ctx, srcID, srcParentID); backErr != nil {
					srcFs.dirCache.FlushDir(srcRemote)
					return fmt.Errorf("the page was moved but could not be renamed (%w), and moving it back failed too: %v", err, backErr)
				}
			}
			return err
		}
	}
	srcFs.dirCache.FlushDir(srcRemote)
	f.dirCache.FlushDir(dstRemote)
	return nil
}

// Check the interfaces are satisfied
var (
	_ fs.Fs              = (*Fs)(nil)
	_ fs.DirCacheFlusher = (*Fs)(nil)
	_ fs.Mover           = (*Fs)(nil)
	_ fs.DirMover        = (*Fs)(nil)
	_ fs.Commander       = (*Fs)(nil)
	_ dircache.DirCacher = (*Fs)(nil)
	_ fs.Object          = (*Object)(nil)
	_ fs.IDer            = (*Object)(nil)
)
