// Tests of the Notion backend against the mock server with its documented
// rules switched on (file types, sizes, order of calls), including the
// failures a real service produces: rate limits, lost answers, dropped
// connections, expired links.
package notion

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/fs/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/DeveloperDobby/nclone/internal/notionmock"
)

var testTime = time.Date(2026, 12, 10, 12, 5, 5, 123456789, time.UTC)

func TestMain(m *testing.M) {
	attachCheckDelay = 0
	os.Exit(m.Run())
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

type env struct {
	t    *testing.T
	ctx  context.Context
	mock *notionmock.Server
	root string // ID of the root page
}

func newEnv(t *testing.T) *env {
	t.Helper()
	mock := notionmock.New(testToken)
	t.Cleanup(mock.Close)
	ctx, ci := fs.AddConfig(context.Background())
	ci.LowLevelRetries = 3
	return &env{t: t, ctx: ctx, mock: mock, root: mock.AddPage("root")}
}

// open makes an Fs for dir under the root page. options are name, value pairs.
func (e *env) open(dir string, options ...string) (*Fs, error) {
	e.t.Helper()
	set := func(key, value string) { e.t.Setenv("RCLONE_CONFIG_NTEST_"+strings.ToUpper(key), value) }
	set("type", "notion")
	set("token", testToken)
	set("root_page", e.root)
	set("api_url", e.mock.URL())
	set("min_sleep", "1ms")
	for i := 0; i+1 < len(options); i += 2 {
		set(options[i], options[i+1])
	}
	f, err := fs.NewFs(e.ctx, "ntest:"+dir)
	if f == nil {
		return nil, err
	}
	return f.(*Fs), err
}

func (e *env) fs(dir string, options ...string) *Fs {
	e.t.Helper()
	f, err := e.open(dir, options...)
	require.NoError(e.t, err)
	return f
}

func md5Hex(data []byte) string {
	sum := md5.Sum(data)
	return hex.EncodeToString(sum[:])
}

func randomBytes(n int) []byte {
	data := make([]byte, n)
	rand.New(rand.NewSource(int64(n))).Read(data)
	return data
}

func (e *env) put(f *Fs, remote string, data []byte) (fs.Object, error) {
	return f.Put(e.ctx, bytes.NewReader(data), object.NewStaticObjectInfo(remote, testTime, int64(len(data)), true, nil, nil))
}

func (e *env) mustPut(f *Fs, remote string, data []byte) fs.Object {
	e.t.Helper()
	o, err := e.put(f, remote, data)
	require.NoError(e.t, err)
	return o
}

func (e *env) read(o fs.Object, options ...fs.OpenOption) []byte {
	e.t.Helper()
	in, err := o.Open(e.ctx, options...)
	require.NoError(e.t, err)
	data, err := io.ReadAll(in)
	require.NoError(e.t, err)
	require.NoError(e.t, in.Close())
	return data
}

// files returns the attachments on a page that are not in the trash.
func (e *env) files(pageID string) []notionmock.Block {
	var out []notionmock.Block
	for _, b := range e.mock.Children(pageID) {
		if b.Kind != "child_page" && b.Kind != "paragraph" {
			out = append(out, b)
		}
	}
	return out
}

func (e *env) pages(pageID string) []notionmock.Block {
	var out []notionmock.Block
	for _, b := range e.mock.Children(pageID) {
		if b.Kind == "child_page" {
			out = append(out, b)
		}
	}
	return out
}

func (e *env) fault(method, pattern string, f notionmock.Fault) {
	f.Method, f.Pattern = method, regexp.MustCompile(pattern)
	e.mock.AddFault(f)
}

func attachedUploads(mock *notionmock.Server) (attached, orphans []notionmock.Upload) {
	for _, u := range mock.Uploads() {
		if u.Attached {
			attached = append(attached, u)
		} else {
			orphans = append(orphans, u)
		}
	}
	return attached, orphans
}

const (
	pathUploads  = `^/v1/file_uploads$`
	pathSend     = `^/v1/file_uploads/[^/]+/send$`
	pathComplete = `^/v1/file_uploads/[^/]+/complete$`
	pathUpload   = `^/v1/file_uploads/[^/]+$`
	pathChildren = `^/v1/blocks/[^/]+/children$`
	pathBlock    = `^/v1/blocks/[^/]+$`
	pathPages    = `^/v1/pages$`
	pathFiles    = `^/files/`
)

// ---------------------------------------------------------------------------
// The normal path
// ---------------------------------------------------------------------------

func TestPutListRead(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	const name = "보고서 최종 v2.pdf"
	data := randomBytes(12345)

	o := e.mustPut(f, name, data)
	assert.Equal(t, name, o.Remote())
	assert.Equal(t, int64(len(data)), o.Size())
	assert.Equal(t, testTime.Truncate(time.Second), o.ModTime(e.ctx))

	// what arrived at Notion
	uploads := e.mock.Uploads()
	require.Len(t, uploads, 1)
	assert.Equal(t, "single_part", uploads[0].Mode)
	assert.Equal(t, name, uploads[0].Filename)
	assert.Equal(t, []string{"upload.pdf"}, uploads[0].PartNames, "the multipart header must carry an ASCII name")
	assert.Equal(t, [][]string{{"file"}}, e.mock.FieldOrders())
	blocks := e.files(e.root)
	require.Len(t, blocks, 1)
	assert.Equal(t, "file", blocks[0].Kind)
	assert.Equal(t, "보고서_최종_v2.pdf", blocks[0].Name, "the mock shows the name the way Notion does")
	assert.Equal(t, name+" · 12345 bytes · 2026-12-10T12:05:05Z · md5 "+md5Hex(data), blocks[0].Caption)
	assert.Equal(t, data, blocks[0].Data)

	// what rclone sees afterwards, through a new Fs
	f2 := e.fs("")
	entries, err := f2.List(e.ctx, "")
	require.NoError(t, err)
	require.Len(t, entries, 1)
	listed := entries[0].(*Object)
	assert.Equal(t, name, listed.Remote())
	assert.Equal(t, int64(len(data)), listed.Size())
	assert.Equal(t, o.ModTime(e.ctx), listed.ModTime(e.ctx))
	assert.Equal(t, blocks[0].ID, listed.ID())
	assert.Equal(t, data, e.read(listed))
	assert.Equal(t, data[100:200], e.read(listed, &fs.RangeOption{Start: 100, End: 199}))
	assert.Equal(t, data[12000:], e.read(listed, &fs.SeekOption{Offset: 12000}))
	assert.Equal(t, 0, e.mock.TokenSentToFileStore(), "the API token must not go to the file store")
}

func TestNestedDirectories(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	e.mustPut(f, "2026/12월/메모.txt", []byte("hello"))

	years := e.pages(e.root)
	require.Len(t, years, 1)
	assert.Equal(t, "2026", years[0].Title)
	months := e.pages(years[0].ID)
	require.Len(t, months, 1)
	assert.Equal(t, "12월", months[0].Title)
	require.Len(t, e.files(months[0].ID), 1)

	// a second file reuses the pages
	e.mustPut(f, "2026/12월/메모2.txt", []byte("again"))
	assert.Len(t, e.pages(e.root), 1)
	assert.Len(t, e.pages(years[0].ID), 1)
	assert.Len(t, e.files(months[0].ID), 2)

	// an Fs rooted in the sub directory sees the same files
	sub := e.fs("2026/12월")
	entries, err := sub.List(e.ctx, "")
	require.NoError(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Remote())
	}
	assert.ElementsMatch(t, []string{"메모.txt", "메모2.txt"}, names)
}

func TestForeignContentIsLeftAlone(t *testing.T) {
	e := newEnv(t)
	e.mock.AddParagraph(e.root, "notes written by hand")
	e.mock.AddExternalFile(e.root, "linked.pdf", "https://example.com/linked.pdf")
	manual := e.mock.AddHostedFile(e.root, "file", "My_Scan.pdf", []byte("scan"), "")
	described := e.mock.AddHostedFile(e.root, "file", "raw.pdf", []byte("described"), "A caption a person wrote")
	e.mock.AddHostedFile(e.root, "image", "photo.png", []byte("png"), "")
	e.mock.AddChildPage(e.root, "") // untitled
	e.mock.AddChildPage(e.root, "Sub")

	f := e.fs("")
	entries, err := f.List(e.ctx, "")
	require.NoError(t, err)
	got := map[string]fs.DirEntry{}
	for _, entry := range entries {
		got[entry.Remote()] = entry
	}
	require.Len(t, got, 4, "entries: %v", entries)
	require.Contains(t, got, "My_Scan.pdf")
	require.Contains(t, got, "raw.pdf", "a caption that was not written by rclone is not a file name")
	require.Contains(t, got, "photo.png", "an image block has no name field: the name comes from its link")
	require.Contains(t, got, "Sub")
	scan := got["My_Scan.pdf"].(*Object)
	assert.Equal(t, int64(-1), scan.Size(), "Notion does not report sizes")
	assert.Equal(t, manual, scan.ID())
	assert.Equal(t, []byte("scan"), e.read(scan))
	assert.Equal(t, described, got["raw.pdf"].(*Object).ID())
	_, isDir := got["Sub"].(fs.Directory)
	assert.True(t, isDir)

	// A page with anything on it is not empty, and nothing was touched.
	before := len(e.mock.AllChildren(e.root))
	sub := e.mock.AddChildPage(e.root, "Notes")
	e.mock.AddParagraph(sub, "keep me")
	assert.Equal(t, fs.ErrorDirectoryNotEmpty, f.Rmdir(e.ctx, "Notes"))
	assert.False(t, e.mock.InTrash(sub))
	assert.Len(t, e.mock.Children(e.root), before+1)
	assert.Equal(t, 0, e.mock.Count(http.MethodDelete, "."))
}

func TestPagination(t *testing.T) {
	e := newEnv(t)
	const total = 250
	for i := 0; i < total; i++ {
		name := fmt.Sprintf("file-%03d.txt", i)
		e.mock.AddHostedFile(e.root, "file", name, []byte(name), formatCaption(name, int64(len(name)), testTime, ""))
	}
	f := e.fs("")
	e.mock.ResetLog()
	entries, err := f.List(e.ctx, "")
	require.NoError(t, err)
	assert.Len(t, entries, total)
	assert.Equal(t, 3, e.mock.Count(http.MethodGet, pathChildren), "250 blocks take three pages of 100")

	o, err := f.NewObject(e.ctx, "file-249.txt")
	require.NoError(t, err)
	assert.Equal(t, []byte("file-249.txt"), e.read(o))
}

func TestMultiPartUpload(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	data := randomBytes(21 * notionmock.MiB) // above the 20 MB single request limit
	o := e.mustPut(f, "big.zip", data)

	uploads := e.mock.Uploads()
	require.Len(t, uploads, 1)
	assert.Equal(t, "multi_part", uploads[0].Mode)
	assert.Equal(t, 3, uploads[0].Parts, "10 MiB parts: 10 + 10 + 1")
	assert.Equal(t, len(data), uploads[0].Size)
	assert.Equal(t, [][]string{{"file", "part_number"}, {"file", "part_number"}, {"file", "part_number"}}, e.mock.FieldOrders())
	assert.Equal(t, 1, e.mock.Count(http.MethodPost, pathComplete))
	blocks := e.files(e.root)
	require.Len(t, blocks, 1)
	assert.True(t, bytes.Equal(data, blocks[0].Data), "the parts must be joined in order")
	assert.True(t, bytes.Equal(data, e.read(o)))
}

func TestSinglePartBoundary(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	e.mustPut(f, "at-limit.zip", randomBytes(singlePartMax))
	e.mustPut(f, "over-limit.zip", randomBytes(singlePartMax+1))
	modes := map[string]string{}
	for _, u := range e.mock.Uploads() {
		modes[u.Filename] = u.Mode
	}
	assert.Equal(t, map[string]string{"at-limit.zip": "single_part", "over-limit.zip": "multi_part"}, modes)
}

func TestWorkspaceLimit(t *testing.T) {
	e := newEnv(t)
	e.mock.MaxUpload = 5 * notionmock.MiB // a free workspace
	f := e.fs("")

	_, err := e.put(f, "new dir/too-big.zip", randomBytes(5*notionmock.MiB+1))
	require.Error(t, err)
	assert.ErrorIs(t, err, errTooLarge)
	assert.True(t, fserrors.IsNoRetryError(err), "trying again cannot help")
	assert.Empty(t, e.mock.Uploads(), "nothing may be sent for a file that is too large")
	assert.Empty(t, e.mock.Children(e.root), "and no page may be made for it")

	e.mustPut(f, "fits.zip", randomBytes(5*notionmock.MiB))
	assert.Len(t, e.files(e.root), 1)
	assert.Equal(t, 1, e.mock.Count(http.MethodGet, `^/v1/users/me$`), "the limit is asked for once")
}

func TestEmptyFile(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	_, err := e.put(f, "dir/empty.txt", nil)
	assert.Equal(t, fs.ErrorCantUploadEmptyFiles, err)
	assert.Equal(t, 0, e.mock.Count(http.MethodPost, "."))
	assert.Equal(t, 0, e.mock.Count(http.MethodPatch, "."))
}

func TestUnknownSize(t *testing.T) {
	e := newEnv(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	f := e.fs("")
	data := randomBytes(1000)

	o, err := f.Put(e.ctx, bytes.NewReader(data), object.NewStaticObjectInfo("stream.txt", testTime, -1, true, nil, nil))
	require.NoError(t, err)
	assert.Equal(t, int64(1000), o.Size())
	assert.Equal(t, data, e.read(o))

	_, err = f.Put(e.ctx, bytes.NewReader(nil), object.NewStaticObjectInfo("empty-stream.txt", testTime, -1, true, nil, nil))
	assert.Equal(t, fs.ErrorCantUploadEmptyFiles, err)

	left, err := filepath.Glob(filepath.Join(tmp, "nclone-spool-*"))
	require.NoError(t, err)
	assert.Empty(t, left, "temporary files must be removed")
	assert.Len(t, e.files(e.root), 1)
}

func TestUnsupportedFileType(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	for _, name := range []string{"data.bin", "문서.hwp", "Makefile"} {
		_, err := e.put(f, name, []byte("content"))
		require.Error(t, err, name)
		assert.True(t, fserrors.IsNoRetryError(err), "%s: trying again cannot help: %v", name, err)
		assert.Contains(t, err.Error(), "Notion refused this file", name)
	}
	assert.Empty(t, e.files(e.root))
	_, orphans := attachedUploads(e.mock)
	assert.Empty(t, orphans, "a refused file leaves no upload behind")
}

func TestSourceShorterOrLongerThanAnnounced(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	data := randomBytes(1000)

	_, err := f.Put(e.ctx, bytes.NewReader(data[:500]), object.NewStaticObjectInfo("short.txt", testTime, 1000, true, nil, nil))
	require.Error(t, err)
	assert.ErrorIs(t, err, io.ErrUnexpectedEOF)

	_, err = f.Put(e.ctx, bytes.NewReader(data), object.NewStaticObjectInfo("long.txt", testTime, 500, true, nil, nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "longer than its announced size")

	assert.Empty(t, e.files(e.root), "nothing may be attached when the byte count is wrong")
	assert.Equal(t, 0, e.mock.Count(http.MethodPatch, pathChildren))
}

func TestNames(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")

	// rclone writes "/" inside a name as its full width form; Notion can hold the real one
	const slashed = "a／b＼c.txt"
	e.mustPut(f, slashed, []byte("1"))
	const spaced = " lead and trail .txt"
	e.mustPut(f, spaced, []byte("2"))
	const meta = "x · 5 bytes · 2020-01-01T00:00:00Z.txt"
	e.mustPut(f, meta, []byte("3"))
	long := strings.Repeat("가", 400) + ".txt" // 1204 bytes: longer than Notion takes as a file name
	e.mustPut(f, long, []byte("4"))

	for _, u := range e.mock.Uploads() {
		assert.LessOrEqual(t, len(u.Filename), 900)
		assert.NotContains(t, u.Filename, "/")
		assert.NotContains(t, u.Filename, `\`)
		assert.True(t, strings.HasSuffix(u.Filename, ".txt"), "the extension must survive: %q", u.Filename)
	}
	captions := map[string]bool{}
	for _, b := range e.files(e.root) {
		captions[strings.SplitN(b.Caption, " · ", 2)[0]] = true
	}
	assert.True(t, captions["a/b＼c.txt"] || captions[`a/b\c.txt`], "the caption holds the real name: %v", captions)

	entries, err := e.fs("").List(e.ctx, "")
	require.NoError(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Remote())
	}
	assert.ElementsMatch(t, []string{slashed, spaced, meta, long}, names)
	for _, name := range []string{slashed, spaced, meta, long} {
		o, err := f.NewObject(e.ctx, name)
		require.NoError(t, err, name)
		assert.Equal(t, int64(1), o.Size(), name)
	}

	// a name that cannot fit in a caption is refused before anything is written
	e.mock.ResetLog()
	_, err = e.put(f, "new dir/"+strings.Repeat("가", 2000)+".txt", []byte("5"))
	require.Error(t, err)
	assert.True(t, fserrors.IsNoRetryError(err))
	assert.Equal(t, 0, e.mock.Count(http.MethodPost, "."))
	assert.Equal(t, 0, e.mock.Count(http.MethodPatch, "."))
}

func TestDuplicateNames(t *testing.T) {
	e := newEnv(t)
	caption := formatCaption("same.txt", 5, testTime, "")
	first := e.mock.AddHostedFile(e.root, "file", "same.txt", []byte("first"), caption)
	e.mock.AddHostedFile(e.root, "file", "same.txt", []byte("other"), caption)
	firstPage := e.mock.AddChildPage(e.root, "dir")
	e.mock.AddChildPage(e.root, "dir")

	f := e.fs("")
	entries, err := f.List(e.ctx, "")
	require.NoError(t, err)
	files, dirs := 0, 0
	for _, entry := range entries {
		if _, ok := entry.(fs.Directory); ok {
			dirs++
			assert.Equal(t, firstPage, entry.(fs.Directory).ID())
		} else {
			files++
		}
	}
	assert.Equal(t, 2, files, "attachments that share a name are all listed")
	assert.Equal(t, 1, dirs, "of pages that share a title only the first is used")
	o, err := f.NewObject(e.ctx, "same.txt")
	require.NoError(t, err)
	assert.Equal(t, first, o.(*Object).ID(), "the first one on the page wins")
}

func TestTrashedBlocksAreIgnored(t *testing.T) {
	e := newEnv(t)
	e.mock.ListTrashed = true // listings include the trash, marked as such
	f := e.fs("")
	o := e.mustPut(f, "gone.txt", []byte("x"))
	e.mustPut(f, "kept.txt", []byte("y"))
	require.NoError(t, o.Remove(e.ctx))
	entries, err := f.List(e.ctx, "")
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "kept.txt", entries[0].Remote())
	_, err = f.NewObject(e.ctx, "gone.txt")
	assert.Equal(t, fs.ErrorObjectNotFound, err)
}

// ---------------------------------------------------------------------------
// Rate limits and lost answers
// ---------------------------------------------------------------------------

func TestRateLimitIsWaitedOut(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	e.fault(http.MethodPost, pathUploads, notionmock.Fault{Status: 429, RetryAfter: "0.05", Times: 2})
	e.fault(http.MethodPost, pathSend, notionmock.Fault{Status: 429, RetryAfter: "0.05"})
	e.fault(http.MethodPatch, pathChildren, notionmock.Fault{Status: 429, RetryAfter: "0.05"})
	e.fault(http.MethodGet, pathChildren, notionmock.Fault{Status: 529})
	e.fault(http.MethodPatch, pathChildren, notionmock.Fault{Status: 409})

	start := time.Now()
	data := randomBytes(2000)
	o := e.mustPut(f, "limited.txt", data)
	assert.GreaterOrEqual(t, time.Since(start), 200*time.Millisecond, "Retry-After must be respected (four waits of 50 ms)")
	assert.Equal(t, data, e.read(o))
	assert.Len(t, e.files(e.root), 1)
	assert.Len(t, e.mock.Uploads(), 1, "a refused request creates nothing")
	assert.Equal(t, 3, e.mock.Count(http.MethodPost, pathUploads))
	assert.Equal(t, 2, e.mock.Count(http.MethodPost, pathSend))
	assert.Equal(t, 3, e.mock.Count(http.MethodPatch, pathChildren))
}

func TestSendWithLostAnswerStartsAFreshUpload(t *testing.T) {
	for name, fault := range map[string]notionmock.Fault{
		"answer lost":        {Status: 502, Apply: true},
		"server error":       {Status: 500},
		"connection dropped": {Drop: true},
		"dropped after work": {Drop: true, Apply: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			f := e.fs("")
			e.fault(http.MethodPost, pathSend, fault)
			data := randomBytes(3000)
			o := e.mustPut(f, "retry.txt", data)
			assert.Equal(t, data, e.read(o))
			blocks := e.files(e.root)
			require.Len(t, blocks, 1)
			assert.Equal(t, data, blocks[0].Data)
			attached, orphans := attachedUploads(e.mock)
			assert.Len(t, attached, 1)
			assert.Len(t, orphans, 1, "the first upload is abandoned, not sent to twice")
			assert.Equal(t, 1, e.mock.Count(http.MethodPatch, pathChildren))
		})
	}
}

func TestSendThatKeepsFailing(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	e.fault(http.MethodPost, pathSend, notionmock.Fault{Status: 500, Times: 100})
	_, err := e.put(f, "never.txt", randomBytes(100))
	require.Error(t, err)
	assert.True(t, fserrors.IsRetryError(err), "nothing is attached, so rclone may try the file again: %v", err)
	assert.Equal(t, singlePartAttempts, e.mock.Count(http.MethodPost, pathSend))
	assert.Empty(t, e.files(e.root))

	// the same Fs works again once the service does
	e.mock.ClearFaults()
	e.mustPut(f, "never.txt", randomBytes(100))
	assert.Len(t, e.files(e.root), 1)
}

func TestAttachWithLostAnswerIsNotRepeated(t *testing.T) {
	for name, fault := range map[string]notionmock.Fault{
		"answer lost":        {Status: 502, Apply: true},
		"gateway timeout":    {Status: 504, Apply: true},
		"dropped after work": {Drop: true, Apply: true},
		"says what it saved": {Status: 503, Apply: true, Committed: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			f := e.fs("")
			e.fault(http.MethodPatch, pathChildren, fault)
			data := randomBytes(3000)
			o := e.mustPut(f, "once.txt", data)

			blocks := e.files(e.root)
			require.Len(t, blocks, 1, "the file must be on the page exactly once")
			assert.Equal(t, blocks[0].ID, o.(*Object).ID())
			assert.Equal(t, 1, e.mock.Count(http.MethodPatch, pathChildren), "an attach that went through must not be sent again")
			assert.Equal(t, data, e.read(o))
			if fault.Committed {
				assert.Equal(t, 0, e.mock.Count(http.MethodGet, pathUpload), "the answer named the block: nothing to check")
			}
		})
	}
}

func TestAttachThatDidNotHappenIsRepeated(t *testing.T) {
	for name, fault := range map[string]notionmock.Fault{
		"server error":       {Status: 500},
		"connection dropped": {Drop: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			f := e.fs("")
			e.fault(http.MethodPatch, pathChildren, fault)
			e.mustPut(f, "second-try.txt", randomBytes(100))
			assert.Len(t, e.files(e.root), 1)
			assert.Equal(t, 2, e.mock.Count(http.MethodPatch, pathChildren))
			assert.Equal(t, 1, e.mock.Count(http.MethodGet, pathUpload), "the upload is asked whether it was attached")
		})
	}
}

func TestAttachWhoseResultCannotBeChecked(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	e.fault(http.MethodPatch, pathChildren, notionmock.Fault{Status: 500, Apply: true})
	e.fault(http.MethodGet, pathUpload, notionmock.Fault{Status: 500, Times: 3})
	data := randomBytes(100)
	_, err := e.put(f, "unsure.txt", data)
	require.Error(t, err, "the outcome is unknown, so success must not be claimed")
	assert.Equal(t, 1, e.mock.Count(http.MethodPatch, pathChildren), "and the attach must not be repeated blindly")

	// rclone tries the file again: the copy that did get attached is found
	// and replaced, so the page ends up with one attachment.
	o := e.mustPut(f, "unsure.txt", data)
	blocks := e.files(e.root)
	require.Len(t, blocks, 1)
	assert.Equal(t, blocks[0].ID, o.(*Object).ID())
}

func TestMultiPartFailures(t *testing.T) {
	data := randomBytes(11 * notionmock.MiB)
	options := []string{"upload_cutoff", "5Mi", "chunk_size", "5Mi"} // 5 + 5 + 1 MiB

	t.Run("a part with a lost answer fails the file cleanly", func(t *testing.T) {
		e := newEnv(t)
		f := e.fs("", options...)
		e.fault(http.MethodPost, pathSend, notionmock.Fault{Status: 502, Apply: true, Skip: 1})
		_, err := e.put(f, "parts.zip", data)
		require.Error(t, err)
		assert.True(t, fserrors.IsRetryError(err), "%v", err)
		assert.Equal(t, 2, e.mock.Count(http.MethodPost, pathSend), "a part is never sent twice")
		assert.Empty(t, e.files(e.root))

		o := e.mustPut(f, "parts.zip", data)
		blocks := e.files(e.root)
		require.Len(t, blocks, 1)
		assert.True(t, bytes.Equal(data, blocks[0].Data))
		assert.True(t, bytes.Equal(data, e.read(o)))
	})

	t.Run("complete with a lost answer is not sent again", func(t *testing.T) {
		e := newEnv(t)
		f := e.fs("", options...)
		e.fault(http.MethodPost, pathComplete, notionmock.Fault{Status: 502, Apply: true})
		e.mustPut(f, "parts.zip", data)
		assert.Equal(t, 1, e.mock.Count(http.MethodPost, pathComplete))
		require.Len(t, e.files(e.root), 1)
		assert.True(t, bytes.Equal(data, e.files(e.root)[0].Data))
	})

	t.Run("complete that did not happen is sent again", func(t *testing.T) {
		e := newEnv(t)
		f := e.fs("", options...)
		e.fault(http.MethodPost, pathComplete, notionmock.Fault{Status: 500})
		e.mustPut(f, "parts.zip", data)
		assert.Equal(t, 2, e.mock.Count(http.MethodPost, pathComplete))
		assert.Len(t, e.files(e.root), 1)
	})

	t.Run("rate limit on a part repeats that part", func(t *testing.T) {
		e := newEnv(t)
		f := e.fs("", options...)
		e.fault(http.MethodPost, pathSend, notionmock.Fault{Status: 429, RetryAfter: "0.01", Skip: 1})
		e.mustPut(f, "parts.zip", data)
		assert.Equal(t, 4, e.mock.Count(http.MethodPost, pathSend))
		require.Len(t, e.files(e.root), 1)
		assert.True(t, bytes.Equal(data, e.files(e.root)[0].Data))
	})
}

// ---------------------------------------------------------------------------
// Replacing and removing
// ---------------------------------------------------------------------------

func TestUpdateReplacesTheAttachment(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	first := e.mustPut(f, "doc.txt", []byte("version one"))
	firstID := first.(*Object).ID()

	// Put on an existing name replaces it
	second := e.mustPut(f, "doc.txt", []byte("version two!"))
	blocks := e.files(e.root)
	require.Len(t, blocks, 1, "one name, one attachment")
	assert.Equal(t, []byte("version two!"), blocks[0].Data)
	assert.True(t, e.mock.InTrash(firstID), "the old block goes to the trash, where Notion keeps it restorable")
	assert.Equal(t, int64(12), second.Size())
	assert.Equal(t, []byte("version two!"), e.read(second))

	// Update on an object from a listing, with a source that has another name
	entries, err := f.List(e.ctx, "")
	require.NoError(t, err)
	listed := entries[0].(*Object)
	src := object.NewStaticObjectInfo("ignored-name.bin", testTime.Add(time.Hour), 5, true, nil, nil)
	require.NoError(t, listed.Update(e.ctx, strings.NewReader("three"), src))
	assert.Equal(t, "doc.txt", listed.Remote())
	assert.Equal(t, int64(5), listed.Size())
	assert.Equal(t, testTime.Add(time.Hour).Truncate(time.Second), listed.ModTime(e.ctx))
	assert.Equal(t, []byte("three"), e.read(listed))
	blocks = e.files(e.root)
	require.Len(t, blocks, 1)
	assert.Equal(t, listed.ID(), blocks[0].ID)
	assert.True(t, strings.HasPrefix(blocks[0].Caption, "doc.txt · 5 bytes · "))
}

func TestUpdateWhenTheOldVersionCannotBeRemoved(t *testing.T) {
	t.Run("temporary failure: the new version is withdrawn", func(t *testing.T) {
		e := newEnv(t)
		f := e.fs("")
		o := e.mustPut(f, "doc.txt", []byte("old")).(*Object)
		oldID := o.ID()
		// both tries at removing the old block fail; removing the new one works
		e.fault(http.MethodDelete, pathBlock, notionmock.Fault{Status: 500, Times: 2})
		src := object.NewStaticObjectInfo("doc.txt", testTime, 3, true, nil, nil)
		err := o.Update(e.ctx, strings.NewReader("new"), src)
		require.Error(t, err)
		assert.False(t, fserrors.IsFatalError(err))
		blocks := e.files(e.root)
		require.Len(t, blocks, 1, "the page must not be left with two attachments of one name")
		assert.Equal(t, oldID, blocks[0].ID)
		assert.Equal(t, []byte("old"), blocks[0].Data)
		assert.Equal(t, oldID, o.ID(), "the object still describes what is on the page")
		assert.Equal(t, []byte("old"), e.read(o))

		// trying again works
		require.NoError(t, o.Update(e.ctx, strings.NewReader("new"), src))
		blocks = e.files(e.root)
		require.Len(t, blocks, 1)
		assert.Equal(t, []byte("new"), blocks[0].Data)
	})

	t.Run("not allowed to delete: stop instead of piling up copies", func(t *testing.T) {
		e := newEnv(t)
		f := e.fs("")
		o := e.mustPut(f, "doc.txt", []byte("old")).(*Object)
		e.fault(http.MethodDelete, pathBlock, notionmock.Fault{Status: 403, Code: "restricted_resource", Times: 100})
		src := object.NewStaticObjectInfo("doc.txt", testTime, 3, true, nil, nil)
		err := o.Update(e.ctx, strings.NewReader("new"), src)
		require.Error(t, err)
		assert.True(t, fserrors.IsFatalError(err), "a sync must stop here, or every run would add another copy: %v", err)
		blocks := e.files(e.root)
		require.Len(t, blocks, 2)
		for _, b := range blocks {
			assert.Contains(t, err.Error(), b.ID, "the error names both blocks")
		}
	})
}

func TestRemove(t *testing.T) {
	for _, strict := range []bool{false, true} {
		t.Run(fmt.Sprintf("deleting twice answers 400=%v", strict), func(t *testing.T) {
			e := newEnv(t)
			e.mock.TrashedDeleteFails = strict
			f := e.fs("")
			o := e.mustPut(f, "bye.txt", []byte("x"))
			require.NoError(t, o.Remove(e.ctx))
			assert.Empty(t, e.files(e.root))
			assert.True(t, e.mock.InTrash(o.(*Object).ID()))
			assert.NoError(t, o.Remove(e.ctx), "removing what is already in the trash is not an error")
			_, err := f.NewObject(e.ctx, "bye.txt")
			assert.Equal(t, fs.ErrorObjectNotFound, err)
			// once its link has run out, a stale object finds out that the block is gone
			e.mock.ExpireURLs()
			_, err = o.Open(e.ctx)
			assert.Equal(t, fs.ErrorObjectNotFound, err)
		})
	}
}

func TestRemoveWithLostAnswer(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	o := e.mustPut(f, "bye.txt", []byte("x"))
	e.fault(http.MethodDelete, pathBlock, notionmock.Fault{Status: 502, Apply: true})
	require.NoError(t, o.Remove(e.ctx))
	assert.Empty(t, e.files(e.root))
	assert.Equal(t, 1, e.mock.Count(http.MethodDelete, pathBlock))

	p := e.mustPut(f, "bye2.txt", []byte("x"))
	e.fault(http.MethodDelete, pathBlock, notionmock.Fault{Status: 500})
	require.NoError(t, p.Remove(e.ctx), "a delete that did not happen is sent once more")
	assert.Empty(t, e.files(e.root))
}

func TestRmdir(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	require.NoError(t, f.Mkdir(e.ctx, "empty"))
	require.NoError(t, f.Mkdir(e.ctx, "full"))
	e.mustPut(f, "full/a.txt", []byte("x"))
	pages := map[string]string{}
	for _, p := range e.pages(e.root) {
		pages[p.Title] = p.ID
	}

	assert.Equal(t, fs.ErrorDirectoryNotEmpty, f.Rmdir(e.ctx, "full"))
	assert.False(t, e.mock.InTrash(pages["full"]))

	require.NoError(t, f.Rmdir(e.ctx, "empty"))
	assert.True(t, e.mock.InTrash(pages["empty"]))
	assert.Equal(t, fs.ErrorDirNotFound, f.Rmdir(e.ctx, "empty"))
	assert.Equal(t, fs.ErrorDirNotFound, f.Rmdir(e.ctx, "never existed"))

	// a sub directory that is the root of an Fs can be removed once it is empty
	sub := e.fs("full")
	assert.Equal(t, fs.ErrorDirectoryNotEmpty, sub.Rmdir(e.ctx, ""))
	o, err := sub.NewObject(e.ctx, "a.txt")
	require.NoError(t, err)
	require.NoError(t, o.Remove(e.ctx))
	require.NoError(t, sub.Rmdir(e.ctx, ""))
	assert.True(t, e.mock.InTrash(pages["full"]))
	assert.False(t, e.mock.InTrash(e.root))
}

func TestDirectoryTrashedBehindOurBack(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	e.mustPut(f, "inbox/a.txt", []byte("a"))
	old := e.pages(e.root)[0].ID
	e.mock.Trash(old) // a person removes the page in Notion while rclone still knows its ID

	_, err := e.put(f, "inbox/b.txt", []byte("b"))
	require.Error(t, err, "a file must not be reported as stored on a page that is in the trash")
	assert.Empty(t, e.pages(e.root))

	// the next attempt looks the directory up again and makes it anew
	e.mustPut(f, "inbox/b.txt", []byte("b"))
	pages := e.pages(e.root)
	require.Len(t, pages, 1)
	assert.NotEqual(t, old, pages[0].ID)
	require.Len(t, e.files(pages[0].ID), 1)
	entries, err := f.List(e.ctx, "inbox")
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "inbox/b.txt", entries[0].Remote())
}

func TestRootPageIsNeverRemoved(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	err := f.Rmdir(e.ctx, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "root_page")
	assert.False(t, e.mock.InTrash(e.root))
	assert.Equal(t, 0, e.mock.Count(http.MethodDelete, "."))
}

func TestMkdirWithLostAnswer(t *testing.T) {
	t.Run("the page was made: it is found, not made twice", func(t *testing.T) {
		e := newEnv(t)
		f := e.fs("")
		e.fault(http.MethodPost, pathPages, notionmock.Fault{Status: 502, Apply: true})
		require.NoError(t, f.Mkdir(e.ctx, "once"))
		assert.Len(t, e.pages(e.root), 1)
		assert.Equal(t, 1, e.mock.Count(http.MethodPost, pathPages))
	})
	t.Run("the page was not made: the error is reported and a later try works", func(t *testing.T) {
		e := newEnv(t)
		f := e.fs("")
		e.fault(http.MethodPost, pathPages, notionmock.Fault{Status: 500})
		err := f.Mkdir(e.ctx, "later")
		require.Error(t, err)
		assert.Empty(t, e.pages(e.root))
		require.NoError(t, f.Mkdir(e.ctx, "later"))
		assert.Len(t, e.pages(e.root), 1)
	})
}

// ---------------------------------------------------------------------------
// Downloads
// ---------------------------------------------------------------------------

func TestDownloadLinkIsRenewed(t *testing.T) {
	t.Run("link about to expire", func(t *testing.T) {
		e := newEnv(t)
		e.mock.URLTTL = 30 * time.Second // less than the safety margin
		f := e.fs("")
		data := randomBytes(500)
		e.mustPut(f, "a.txt", data)
		o, err := f.NewObject(e.ctx, "a.txt")
		require.NoError(t, err)
		e.mock.ResetLog()
		assert.Equal(t, data, e.read(o))
		assert.Equal(t, 1, e.mock.Count(http.MethodGet, pathBlock), "a fresh link is asked for before the download")
		assert.Equal(t, 1, e.mock.Count(http.MethodGet, pathFiles))
	})
	t.Run("link refused earlier than announced", func(t *testing.T) {
		e := newEnv(t)
		f := e.fs("")
		data := randomBytes(500)
		e.mustPut(f, "a.txt", data)
		o, err := f.NewObject(e.ctx, "a.txt")
		require.NoError(t, err)
		e.mock.ExpireURLs()
		e.mock.ResetLog()
		assert.Equal(t, data, e.read(o))
		assert.Equal(t, 2, e.mock.Count(http.MethodGet, pathFiles), "refused once, then fetched with a new link")
		assert.Equal(t, 1, e.mock.Count(http.MethodGet, pathBlock))
	})
	t.Run("link still valid is used as it is", func(t *testing.T) {
		e := newEnv(t)
		f := e.fs("")
		data := randomBytes(500)
		e.mustPut(f, "a.txt", data)
		o, err := f.NewObject(e.ctx, "a.txt")
		require.NoError(t, err)
		e.mock.ResetLog()
		assert.Equal(t, data, e.read(o))
		assert.Equal(t, []Request{{http.MethodGet}}, methodsOf(e.mock.Requests()))
	})
}

type Request struct{ Method string }

func methodsOf(requests []notionmock.Request) []Request {
	var out []Request
	for _, r := range requests {
		out = append(out, Request{r.Method})
	}
	return out
}

func TestDownloadIsRetried(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	data := randomBytes(500)
	o := e.mustPut(f, "a.txt", data)
	e.fault(http.MethodGet, pathFiles, notionmock.Fault{Status: 503})
	e.fault(http.MethodGet, pathFiles, notionmock.Fault{Drop: true})
	assert.Equal(t, data, e.read(o))
	assert.Equal(t, 0, e.mock.TokenSentToFileStore())
}

// ---------------------------------------------------------------------------
// Configuration and credentials
// ---------------------------------------------------------------------------

func TestBadToken(t *testing.T) {
	e := newEnv(t)
	const wrong = "secret_wrongTokenValue9876543210"

	// With a sub directory the token is used straight away.
	_, err := e.open("sub", "token", wrong)
	require.Error(t, err)
	assert.True(t, fserrors.IsFatalError(err), "a rejected token must stop rclone at once: %v", err)
	assert.Contains(t, err.Error(), "401")
	assert.NotContains(t, err.Error(), wrong, "the token must never appear in an error")

	// At the root page nothing is asked until the first listing.
	f, err := e.open("", "token", wrong)
	require.NoError(t, err)
	_, err = f.List(e.ctx, "")
	require.Error(t, err)
	assert.True(t, fserrors.IsFatalError(err))
	assert.NotContains(t, err.Error(), wrong)

	for _, malformed := range []string{"has space", "line\nbreak", "한글토큰", ""} {
		_, err := e.open("", "token", malformed)
		require.Error(t, err, "%q", malformed)
		if malformed != "" {
			assert.NotContains(t, err.Error(), malformed)
		}
	}
	assert.Equal(t, 0, e.mock.Count(http.MethodPost, "."), "nothing is written with a bad token")

	// a token pasted with quotes at an rclone config prompt, which keeps them
	f, err = e.open("", "token", `"`+testToken+`"`)
	require.NoError(t, err)
	_, err = f.List(e.ctx, "")
	require.NoError(t, err, "the quotes around a pasted token are removed")
}

func utf16Bytes(text string, order binary.ByteOrder, mark bool) []byte {
	units := utf16.Encode([]rune(text))
	if mark {
		units = append([]uint16{0xFEFF}, units...)
	}
	out := make([]byte, 2*len(units))
	for i, unit := range units {
		order.PutUint16(out[2*i:], unit)
	}
	return out
}

func TestTokenFile(t *testing.T) {
	e := newEnv(t)
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		full := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(full, data, 0o600))
		return full
	}
	// the ways an editor on Windows may have saved the file
	for name, data := range map[string][]byte{
		"plain":                    []byte(testToken),
		"with a line end":          []byte(testToken + "\r\n"),
		"UTF-8 with a mark":        append([]byte{0xEF, 0xBB, 0xBF}, testToken+"\n"...),
		"UTF-16 little endian":     utf16Bytes(testToken+"\r\n", binary.LittleEndian, true),
		"UTF-16 without a mark":    utf16Bytes(testToken, binary.LittleEndian, false),
		"UTF-16 big endian":        utf16Bytes(testToken+"\n", binary.BigEndian, true),
		"UTF-16 big, without mark": utf16Bytes(testToken, binary.BigEndian, false),
	} {
		f, err := e.open("", "token", "", "token_file", write("token.txt", data))
		require.NoError(t, err, name)
		_, err = f.List(e.ctx, "")
		require.NoError(t, err, "%s: the token read from the file must be the one Notion accepts", name)
	}

	_, err := e.open("", "token", "", "token_file", filepath.Join(dir, "missing.txt"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "can't read token_file")

	write("hidden.txt.txt", []byte(testToken))
	_, err = e.open("", "token", "", "token_file", filepath.Join(dir, "hidden.txt"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Windows may be hiding the extension")

	_, err = e.open("", "token", "", "token_file", write("empty.txt", []byte(" \r\n")))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty")

	_, err = e.open("", "token", "", "token_file", write("two.txt", []byte("secret_first\nsecret_second\n")))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "secret_first", "what is in the file is never shown")

	_, err = e.open("", "token_file", write("ok.txt", []byte(testToken)))
	require.Error(t, err, "token and token_file together are refused")
	assert.NotContains(t, err.Error(), testToken)

	_, err = e.open("", "token", "", "token_file", "")
	require.Error(t, err, "neither of the two set")
	assert.Contains(t, err.Error(), "no token is set")

	// a token in quotes inside the file
	f, err := e.open("", "token", "", "token_file", write("quoted.txt", []byte(`"`+testToken+`"`+"\r\n")))
	require.NoError(t, err)
	_, err = f.List(e.ctx, "")
	require.NoError(t, err, "the quotes around the token in the file are removed")

	// a path in quotes, as "Copy as path" in Windows Explorer gives it
	okFile := write("ok.txt", []byte(testToken))
	for _, quoted := range []string{`"` + okFile + `"`, `'` + okFile + `'`, " \"" + okFile + "\" "} {
		f, err := e.open("", "token", "", "token_file", quoted)
		require.NoError(t, err, quoted)
		_, err = f.List(e.ctx, "")
		require.NoError(t, err, quoted)
	}

	// A mistyped path is shown, so that the mistake can be seen, with a hint
	// when it is not a full path, such as "C/User/..." for "C:\Users\...".
	_, err = e.open("", "token", "", "token_file", "C/User/nobody/notion_token.txt")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"C/User/nobody/notion_token.txt"`)
	assert.Contains(t, err.Error(), "not a full path")

	// a path given as the token itself is caught before anything is sent
	before := len(e.mock.Requests())
	for _, path := range []string{`C:\Users\me\notion_token.txt`, "/home/me/notion_token.txt", "notion_token.TXT"} {
		_, err = e.open("", "token_file", "", "token", path)
		require.Error(t, err, path)
		assert.Contains(t, err.Error(), "token_file", path)
	}
	assert.Equal(t, before, len(e.mock.Requests()))
}

// Whoever chooses to type the token in, rather than give a token file, is
// told where both kinds of token are issued.
func TestTokenHelpSaysWhereToGetOne(t *testing.T) {
	info, err := fs.Find("notion")
	require.NoError(t, err)
	help := map[string]string{}
	for _, option := range info.Options {
		help[option.Name] = strings.Join(strings.Fields(option.Help), " ") // as one line
	}
	for _, link := range []string{
		"https://app.notion.com/developers/connections", // connection (integration) token
		"https://www.notion.so/developers/tokens",       // personal access token
	} {
		assert.Contains(t, help["token"], link)
	}
	assert.Contains(t, help["token_file"], "next option", "token_file says where to go to type the token instead")
}

// A token typed into another option, such as token_file, must never be
// shown back in a message.
func TestTokenInTheWrongOption(t *testing.T) {
	e := newEnv(t)
	tokens := []string{
		"ntn_FakeTokenForTests_000",            // fake, and shorter than a real token
		"secret_FakeTokenForTests_000",         // fake, and shorter than a real token
		"AbCdEfGhIjKlMnOpQrStUvWxYz0123456789", // no known prefix
	}
	open := func(options ...string) error {
		_, err := e.open("", append([]string{"token_file", ""}, options...)...)
		return err
	}
	for _, token := range tokens {
		for _, option := range [][]string{
			{"token_file", token, "token", ""},
			{"root_page", token},
			{"api_url", token},
		} {
			err := open(option...)
			require.Error(t, err, "%s set to a token", option[0])
			assert.NotContains(t, err.Error(), token, option[0])
			assert.NotContains(t, err.Error(), token[:12], "%s: no part of the value is shown", option[0])
		}
	}
	// the messages say what to do instead
	err := open("token_file", tokens[0], "token", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must be the path of")
	err = open("root_page", tokens[1])
	require.Error(t, err)
	assert.Contains(t, err.Error(), "keep the token in token_file")
	assert.Empty(t, e.mock.Requests(), "nothing is sent anywhere")

	// rclone config redacted hides what these options hold
	info, err := fs.Find("notion")
	require.NoError(t, err)
	for _, option := range info.Options {
		switch option.Name {
		case "token", "token_file", "root_page":
			assert.True(t, option.Sensitive, "%s must be hidden by rclone config redacted", option.Name)
		}
	}
}

// The token rclone is using must never end up as an attachment, whatever
// file it sits in, the token file itself included.
func TestNeverUploadsItsOwnToken(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	for name, data := range map[string][]byte{
		"notion_token.txt":       []byte(testToken + "\r\n"),
		"rclone.conf.txt":        []byte("[notion]\ntype = notion\ntoken = " + testToken + "\nroot_page = x\n"),
		"saved-by-notepad.txt":   utf16Bytes(testToken+"\r\n", binary.LittleEndian, true),
		"big-endian.txt":         utf16Bytes("token: "+testToken, binary.BigEndian, true),
		"inside-a-big-file.json": append(append(randomBytes(100000), testToken...), randomBytes(5000)...),
	} {
		_, err := e.put(f, "dir/"+name, data)
		require.Error(t, err, name)
		assert.ErrorIs(t, err, errHoldsToken, name)
		assert.True(t, fserrors.IsNoRetryError(err), name)
		assert.NotContains(t, err.Error(), testToken, name)
	}
	assert.Empty(t, e.mock.Uploads(), "nothing is sent, not even to an upload that is never attached")
	assert.Equal(t, 0, e.mock.Count(http.MethodPatch, pathChildren))

	// a token that lies across the border between two parts is found too
	parts := e.fs("", "upload_cutoff", "5Mi", "chunk_size", "5Mi")
	data := randomBytes(11 * notionmock.MiB)
	copy(data[5*notionmock.MiB-10:], testToken)
	_, err := e.put(parts, "split.zip", data)
	require.Error(t, err)
	assert.ErrorIs(t, err, errHoldsToken)
	assert.Equal(t, 0, e.mock.Count(http.MethodPatch, pathChildren))
	assert.Equal(t, 0, e.mock.Count(http.MethodPost, pathComplete))
	attached, _ := attachedUploads(e.mock)
	assert.Empty(t, attached)
	for _, page := range append(e.pages(e.root), notionmock.Block{ID: e.root}) {
		assert.Empty(t, e.files(page.ID))
	}

	// and an ordinary file of the same shape goes through
	e.mustPut(parts, "fine.zip", randomBytes(11*notionmock.MiB))
	e.mustPut(f, "fine.txt", []byte("secret_someOtherTokenThatIsNotOurs"))
	assert.Len(t, e.files(e.root), 2)
}

func TestRootPageProblems(t *testing.T) {
	e := newEnv(t)
	// a page the connection cannot see answers 404, like one that does not exist
	const unshared = "11111111-2222-4333-8444-555555555555"
	f, err := e.open("", "root_page", unshared)
	require.NoError(t, err)
	_, err = f.List(e.ctx, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "shared with the connection")

	_, err = e.open("", "root_page", "not a page id")
	require.Error(t, err)

	// the forms in which people have the page: URL with title, bare ID, ID without dashes
	compact := strings.ReplaceAll(e.root, "-", "")
	for _, form := range []string{
		e.root,
		compact,
		"https://www.notion.so/My-page-" + compact,
		"https://www.notion.so/workspace/My-page-" + compact + "?pvs=4",
		// pasted with quotes at an rclone config prompt, which keeps them
		`"https://app.notion.com/p/My-page-` + compact + `"`,
		"'" + e.root + "'",
	} {
		f, err := e.open("", "root_page", form)
		require.NoError(t, err, form)
		_, err = f.List(e.ctx, "")
		require.NoError(t, err, form)
	}
}

func TestOptionLimits(t *testing.T) {
	e := newEnv(t)
	for _, bad := range [][]string{
		{"chunk_size", "4Mi"},
		{"chunk_size", "20Mi"},
		{"upload_cutoff", "21M"},
		{"upload_cutoff", "0"},
		{"api_url", "ftp://example.com"},
	} {
		_, err := e.open("", bad...)
		assert.Error(t, err, "%v", bad)
	}
}

// ---------------------------------------------------------------------------
// Several transfers at once
// ---------------------------------------------------------------------------

func TestConcurrentPuts(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	const workers = 8
	var wg sync.WaitGroup
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = e.put(f, fmt.Sprintf("shared dir/file-%d.txt", i), randomBytes(1000+i))
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err, "worker %d", i)
	}
	pages := e.pages(e.root)
	require.Len(t, pages, 1, "the directory is made once, however many transfers need it")
	blocks := e.files(pages[0].ID)
	require.Len(t, blocks, workers)
	seen := map[string]bool{}
	for _, b := range blocks {
		seen[b.Caption] = true
	}
	assert.Len(t, seen, workers)
}

// ---------------------------------------------------------------------------
// Pure functions
// ---------------------------------------------------------------------------

func TestCaptionRoundTrip(t *testing.T) {
	const sum = "0123456789abcdef0123456789abcdef"
	for _, name := range []string{
		"plain.txt",
		"보고서 최종.pdf",
		"x · 5 bytes · 2020-01-01T00:00:00Z",
		"x · 5 bytes · 2020-01-01T00:00:00Z · 7 bytes · 2021-01-01T00:00:00Z.txt",
		"x · 5 bytes · 2020-01-01T00:00:00Z · md5 " + sum,
		"x · md5 " + sum,
		" · ",
		"a/b",
	} {
		for _, size := range []int64{1, 12345, 5 << 30} {
			for _, md5sum := range []string{"", sum} {
				info := parseCaption(formatCaption(name, size, testTime, md5sum))
				assert.True(t, info.hasMeta, name)
				assert.Equal(t, name, info.name)
				assert.Equal(t, size, info.size)
				assert.Equal(t, testTime.Truncate(time.Second), info.modTime)
				assert.Equal(t, md5sum, info.md5, name)
			}
		}
	}
	// a caption written before v0.2.0 has no checksum
	info := parseCaption("old.txt · 5 bytes · 2026-12-10T12:05:05Z")
	assert.True(t, info.hasMeta)
	assert.Equal(t, "old.txt", info.name)
	assert.Equal(t, "", info.md5)
	// years that would not fit the format are clamped, so the caption stays readable
	for _, odd := range []time.Time{time.Date(12345, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(-5, 1, 1, 0, 0, 0, 0, time.UTC), {}} {
		info := parseCaption(formatCaption("f", 1, odd, sum))
		assert.True(t, info.hasMeta, "%v", odd)
		assert.Equal(t, "f", info.name)
		assert.Equal(t, sum, info.md5)
	}
	for _, foreign := range []string{"", "A caption a person wrote", "report.pdf · 12 bytes", "x · 5 bytes · 2020-01-01T00:00:00Z trailing",
		"x · -5 bytes · 2020-01-01T00:00:00Z", "x · 5 bytes · 2020-13-01T00:00:00Z",
		"x · 5 bytes · 2020-01-01T00:00:00Z · md5 " + strings.ToUpper(sum), "x · 5 bytes · 2020-01-01T00:00:00Z · md5 " + sum[:31],
		"x · 5 bytes · 2020-01-01T00:00:00Z · md5 " + sum + "0"} {
		assert.False(t, parseCaption(foreign).hasMeta, "%q", foreign)
	}
}

func TestTruncateUnits(t *testing.T) {
	assert.Equal(t, "short.txt", truncateUnits("short.txt", 100))
	long := truncateUnits(strings.Repeat("가", 150)+".pdf", 100)
	assert.Equal(t, 100, utf16Len(long))
	assert.True(t, strings.HasSuffix(long, ".pdf"))
	emoji := truncateUnits(strings.Repeat("😀", 60)+".png", 100) // two UTF-16 units each
	assert.LessOrEqual(t, utf16Len(emoji), 100)
	assert.True(t, strings.HasSuffix(emoji, ".png"))
	assert.Equal(t, strings.ToValidUTF8(emoji, "?"), emoji)
	assert.Equal(t, "a_b_c.txt", shownFileName(`a/b\c.txt`))
}

func TestParsePageID(t *testing.T) {
	const want = "1a2b3c4d-5e6f-4a1b-8c2d-3e4f5a6b7c8d"
	for _, in := range []string{
		"1a2b3c4d-5e6f-4a1b-8c2d-3e4f5a6b7c8d",
		"1a2b3c4d5e6f4a1b 8c2d3e4f5a6b7c8d"[:16] + "8c2d3e4f5a6b7c8d",
		"1A2B3C4D5E6F4A1B8C2D3E4F5A6B7C8D",
		"  1a2b3c4d5e6f4a1b8c2d3e4f5a6b7c8d\n",
		"https://www.notion.so/test-1a2b3c4d5e6f4a1b8c2d3e4f5a6b7c8d",
		"https://www.notion.so/team/test-1a2b3c4d5e6f4a1b8c2d3e4f5a6b7c8d?pvs=4#abc",
		"https://app.notion.com/p/1a2b3c4d5e6f4a1b8c2d3e4f5a6b7c8d",
		"https://www.notion.so/team/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa?v=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb&p=1a2b3c4d5e6f4a1b8c2d3e4f5a6b7c8d&pm=s",
	} {
		got, err := parsePageID(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, in := range []string{"", "   ", "test", "https://www.notion.so/test", "1a2b3c4d-5e6f-4a1b-8c2d", "zz2b3c4d5e6f4a1b8c2d3e4f5a6b7c8d"} {
		_, err := parsePageID(in)
		assert.Error(t, err, "%q", in)
	}
}

func TestUploadNames(t *testing.T) {
	assert.Equal(t, "upload.pdf", partFileName("보고서.PDF"))
	assert.Equal(t, "upload.bin", partFileName("Makefile"))
	assert.Equal(t, "upload.bin", partFileName(`evil.p"df`))
	assert.Equal(t, "upload.bin", partFileName("x.한글"))
	assert.Equal(t, "a_b_c.txt", uploadFileName(`a/b\c.txt`))
	long := uploadFileName(strings.Repeat("가", 400) + ".txt")
	assert.LessOrEqual(t, len(long), fileNameMaxBytes)
	assert.True(t, strings.HasSuffix(long, ".txt"))
	assert.True(t, strings.HasPrefix(long, "가가"))
	assert.Equal(t, strings.ToValidUTF8(long, "?"), long, "a name is never cut in the middle of a character")
}

func TestErrorsDoNotLeakTheToken(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	var all []error
	e.fault("", ".", notionmock.Fault{Status: 500, Times: 1000})
	_, err := f.List(e.ctx, "")
	all = append(all, err)
	_, err = e.put(f, "a.txt", []byte("x"))
	all = append(all, err)
	all = append(all, f.Mkdir(e.ctx, "d"))
	e.mock.ClearFaults()
	e.fault("", ".", notionmock.Fault{Drop: true, Times: 1000})
	_, err = f.List(e.ctx, "")
	all = append(all, err)
	for _, err := range all {
		require.Error(t, err)
		assert.NotContains(t, err.Error(), testToken)
		assert.NotContains(t, fmt.Sprintf("%+v %#v", err, errors.Unwrap(err)), testToken)
	}
}
