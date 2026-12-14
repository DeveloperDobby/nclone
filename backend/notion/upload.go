package notion

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/lib/dircache"
)

const (
	// A request that sends file data and fails without a clear answer is
	// repeated with a fresh upload this many times in total. Nothing is
	// attached at that point, so a leftover upload simply expires.
	singlePartAttempts = 3
	// An attach whose outcome is unknown is checked and, when it is confirmed
	// not to have happened, repeated this many times in total.
	attachAttempts = 3
)

// attachCheckDelay is how long to wait before asking Notion whether an attach
// with an unknown outcome went through. It is a variable for the tests.
var attachCheckDelay = 2 * time.Second

// errTooLarge is returned for a file the workspace does not accept.
var errTooLarge = errors.New("file is larger than this Notion workspace accepts")

// errHoldsToken is returned for a file that contains the token rclone is using.
var errHoldsToken = errors.New("this file contains the Notion token that nclone is using, so it is not uploaded: " +
	"keep the token file and the rclone config file out of what you copy to Notion")

// secretScanner looks for the token in data that arrives piece by piece.
type secretScanner struct {
	secrets [][]byte
	tail    []byte // the end of the data seen so far, for a token split across two pieces
}

func (s *secretScanner) found(data []byte) bool {
	keep := 0
	for _, secret := range s.secrets {
		keep = max(keep, len(secret)-1)
	}
	joined := append(append([]byte(nil), s.tail...), data[:min(len(data), keep)]...)
	for _, secret := range s.secrets {
		if len(secret) > 0 && (bytes.Contains(data, secret) || bytes.Contains(joined, secret)) {
			return true
		}
	}
	if len(data) >= keep {
		s.tail = append(s.tail[:0], data[len(data)-keep:]...)
	} else {
		s.tail = append(s.tail, data...)
		if len(s.tail) > keep {
			s.tail = append([]byte(nil), s.tail[len(s.tail)-keep:]...)
		}
	}
	return false
}

func utf16Len(s string) int {
	return len(utf16.Encode([]rune(s)))
}

// uploadFileName is the file name given to Notion when an upload is created.
// The true name lives in the caption, so this one only has to be acceptable:
// path separators are replaced and it is cut to the documented length.
func uploadFileName(name string) string {
	name = strings.NewReplacer("/", "_", `\`, "_").Replace(name)
	return truncateBytes(name, fileNameMaxBytes)
}

// workspaceLimit returns the largest file size the workspace accepts, or 0 if
// Notion does not report one for this token.
func (f *Fs) workspaceLimit(ctx context.Context) (int64, error) {
	f.limitMu.Lock()
	defer f.limitMu.Unlock()
	if f.limitKnown {
		return f.uploadLimit, nil
	}
	me, err := f.getMe(ctx)
	var apiErr *apiError
	switch {
	case err == nil:
		f.uploadLimit = me.Bot.WorkspaceLimits.MaxFileUploadSize
	case errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500 &&
		apiErr.Status != http.StatusUnauthorized && apiErr.Status != http.StatusTooManyRequests:
		// The token cannot read its own user: carry on without a limit and
		// let Notion refuse a file that is too large.
		fs.Debugf(f, "Could not read the workspace upload limit: %v", err)
		f.uploadLimit = 0
	default:
		return 0, err
	}
	f.limitKnown = true
	return f.uploadLimit, nil
}

// spool copies a stream of unknown length to a temporary file, because the
// number of parts has to be stated before the first byte is sent.
func spool(ctx context.Context, in io.Reader) (file *os.File, size int64, cleanup func(), err error) {
	file, err = os.CreateTemp("", "nclone-spool-*")
	if err != nil {
		return nil, 0, nil, fmt.Errorf("failed to create a temporary file: %w", err)
	}
	cleanup = func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}
	size, err = io.Copy(file, in)
	if err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		cleanup()
		return nil, 0, nil, err
	}
	return file, size, cleanup, nil
}

// buildPart reads exactly n bytes from in and returns them as the body of a
// send request. partNumber is 0 for a single part upload. The file field
// comes first and part_number after it, as in the documented examples.
//
// The bytes read are also shown to scan, which reports whether they must not
// be uploaded.
func buildPart(in io.Reader, n int64, partName string, partNumber int, scan *secretScanner) (payload []byte, contentType string, err error) {
	var body bytes.Buffer
	body.Grow(int(n) + 1024)
	writer := multipart.NewWriter(&body)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", `form-data; name="file"; filename="`+partName+`"`)
	header.Set("Content-Type", "application/octet-stream")
	part, err := writer.CreatePart(header)
	if err != nil {
		return nil, "", err
	}
	start := body.Len()
	copied, err := io.CopyN(part, in, n)
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, "", fmt.Errorf("the source ended or failed after %d of %d expected bytes: %w", copied, n, err)
	}
	if scan.found(body.Bytes()[start:]) {
		return nil, "", fserrors.NoRetryError(errHoldsToken)
	}
	if partNumber > 0 {
		if err = writer.WriteField("part_number", strconv.Itoa(partNumber)); err != nil {
			return nil, "", err
		}
	}
	if err = writer.Close(); err != nil {
		return nil, "", err
	}
	return body.Bytes(), writer.FormDataContentType(), nil
}

// expectEOF checks that the source has nothing left after the announced size.
// Notion provides no checksum, so the byte count is the only check there is.
func expectEOF(in io.Reader) error {
	var one [1]byte
	for {
		n, err := in.Read(one[:])
		if n > 0 {
			return errors.New("the source is longer than its announced size: it may be changing")
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// rejected explains a file that Notion refused when the upload was created or
// its data was sent. Trying again would not help.
func rejected(name string, err error) error {
	if !isStatus(err, http.StatusBadRequest) {
		return err
	}
	hint := "Notion refused this file"
	if ext := strings.ToLower(path.Ext(name)); ext == "" {
		hint += " (it has no extension, and Notion decides the file type from the extension)"
	} else {
		hint += " (Notion accepts only certain file types; " + ext + " may not be one of them)"
	}
	return fserrors.NoRetryError(fmt.Errorf("%s: %w", hint, err))
}

// uploadSingle sends a file of at most the single part limit.
func (f *Fs) uploadSingle(ctx context.Context, in io.Reader, name string, size int64) (string, error) {
	payload, contentType, err := buildPart(in, size, partFileName(name), 0, &secretScanner{secrets: f.secrets})
	if err != nil {
		return "", err
	}
	if err := expectEOF(in); err != nil {
		return "", err
	}
	var lastErr error
	for attempt := 1; attempt <= singlePartAttempts; attempt++ {
		id, err := f.createUpload(ctx, uploadFileName(name), 0)
		if err != nil {
			return "", rejected(name, err)
		}
		result, err := f.sendPart(ctx, id, payload, contentType)
		if err == nil {
			if result.Status != "" && result.Status != "uploaded" {
				return "", fmt.Errorf("upload %s is %q after its data was sent, expected \"uploaded\"", id, result.Status)
			}
			return id, nil
		}
		var unknown *errUnknownOutcome
		if !errors.As(err, &unknown) {
			return "", rejected(name, err)
		}
		lastErr = err
		fs.Debugf(f, "Sending %q failed without a clear answer (attempt %d of %d), starting a fresh upload: %v", name, attempt, singlePartAttempts, err)
	}
	return "", fserrors.RetryError(lastErr)
}

// uploadMulti sends a file in several parts, one after the other.
func (f *Fs) uploadMulti(ctx context.Context, in io.Reader, name string, size, chunk int64, parts int) (string, error) {
	id, err := f.createUpload(ctx, uploadFileName(name), parts)
	if err != nil {
		return "", rejected(name, err)
	}
	partName := partFileName(name)
	scan := &secretScanner{secrets: f.secrets}
	remaining := size
	for number := 1; number <= parts; number++ {
		payload, contentType, err := buildPart(in, min(chunk, remaining), partName, number, scan)
		if err != nil {
			return "", err
		}
		if _, err := f.sendPart(ctx, id, payload, contentType); err != nil {
			var unknown *errUnknownOutcome
			if errors.As(err, &unknown) {
				// Whether Notion kept the part is not known and a part cannot
				// be sent twice with a known result: start the file again.
				return "", fserrors.RetryError(fmt.Errorf("sending part %d of %d: %w", number, parts, err))
			}
			return "", rejected(name, fmt.Errorf("sending part %d of %d: %w", number, parts, err))
		}
		remaining -= min(chunk, remaining)
	}
	if err := expectEOF(in); err != nil {
		return "", err
	}
	result, err := f.completeUpload(ctx, id)
	var unknown *errUnknownOutcome
	if errors.As(err, &unknown) {
		state, getErr := f.getUpload(ctx, id)
		switch {
		case getErr != nil:
			return "", fserrors.RetryError(fmt.Errorf("completing the upload: %w", err))
		case state.Status == "uploaded":
			return id, nil
		case state.Status == "pending":
			result, err = f.completeUpload(ctx, id)
		}
	}
	if err != nil {
		if errors.As(err, &unknown) {
			return "", fserrors.RetryError(fmt.Errorf("completing the upload: %w", err))
		}
		return "", fmt.Errorf("completing the upload: %w", err)
	}
	if result.Status != "" && result.Status != "uploaded" {
		return "", fmt.Errorf("upload %s is %q after it was completed, expected \"uploaded\"", id, result.Status)
	}
	return id, nil
}

// upload sends size bytes from in and returns the ID of the finished upload
// and the MD5 checksum of the bytes sent. Nothing is attached yet, so a
// failure here leaves nothing on any page.
func (f *Fs) upload(ctx context.Context, in io.Reader, name string, size int64) (id, md5sum string, err error) {
	chunk := int64(f.opt.ChunkSize)
	parts := (size + chunk - 1) / chunk
	single := size <= int64(f.opt.UploadCutoff) || parts < 2
	if !single && parts > maxParts {
		return "", "", fserrors.NoRetryError(fmt.Errorf("file needs %d parts but Notion allows %d: increase chunk_size", parts, maxParts))
	}
	// Every byte is read exactly once, so the checksum is of what was sent.
	hasher := md5.New()
	in = io.TeeReader(in, hasher)
	if single {
		id, err = f.uploadSingle(ctx, in, name, size)
	} else {
		id, err = f.uploadMulti(ctx, in, name, size, chunk, int(parts))
	}
	if err != nil {
		return "", "", err
	}
	return id, hex.EncodeToString(hasher.Sum(nil)), nil
}

// findAttached returns the last block on the page that carries the caption.
func (f *Fs) findAttached(ctx context.Context, pageID, caption string) (*block, error) {
	blocks, err := f.listChildren(ctx, pageID)
	if err != nil {
		return nil, err
	}
	for i := len(blocks) - 1; i >= 0; i-- {
		if att := blocks[i].attachment(); att != nil && plainText(att.Caption) == caption {
			return &blocks[i], nil
		}
	}
	return nil, errors.New("no block with the expected caption is on the page yet")
}

// attach puts a finished upload on the page as a file block.
//
// This is the one request that must not be repeated blindly: doing it twice
// would attach the file twice. When its outcome is unknown, Notion is asked
// whether the upload has been attached before anything else is done.
func (f *Fs) attach(ctx context.Context, pageID, uploadID, caption string) (*block, error) {
	f.attachMu.Lock()
	defer f.attachMu.Unlock()
	var lastErr error
	for attempt := 1; attempt <= attachAttempts; attempt++ {
		b, err := f.appendFileBlock(ctx, pageID, uploadID, caption)
		if err == nil {
			return b, nil
		}
		var unknown *errUnknownOutcome
		if !errors.As(err, &unknown) {
			return nil, f.explain(err)
		}
		lastErr = err
		fs.Debugf(f, "Attaching upload %s failed without a clear answer (attempt %d of %d), checking: %v", uploadID, attempt, attachAttempts, err)

		// The error itself may name what was saved.
		var apiErr *apiError
		if errors.As(err, &apiErr) {
			if id := apiErr.committedID(); id != "" {
				if saved, getErr := f.getBlock(ctx, id); getErr == nil {
					return saved, nil
				}
				return &block{ID: id, Type: "file"}, nil
			}
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(attachCheckDelay):
		}
		state, getErr := f.getUpload(ctx, uploadID)
		if getErr != nil {
			return nil, fmt.Errorf("attaching failed (%w) and its result could not be checked: %v", err, getErr)
		}
		if state.attached() {
			saved, findErr := f.findAttached(ctx, pageID, caption)
			if findErr != nil {
				return nil, fmt.Errorf("the file was attached but its block could not be found: %w", findErr)
			}
			return saved, nil
		}
		if state.Status != "uploaded" {
			return nil, fmt.Errorf("the upload is %q and can no longer be attached: %w", state.Status, err)
		}
		// Confirmed: not attached. Try again.
	}
	return nil, fserrors.RetryError(lastErr)
}

// putNew uploads a file and attaches it to the page of its directory, without
// looking for an attachment of the same name.
func (f *Fs) putNew(ctx context.Context, in io.Reader, remote string, size int64, modTime time.Time) (*Object, error) {
	name := f.opt.Enc.FromStandardName(path.Base(remote))
	// The caption has to fit in one text item, whatever the size turns out to
	// be. The checksum is left out of a caption it would make too long.
	if utf16Len(formatCaption(name, 1<<62, modTime, "")) > richTextMaxUnits {
		return nil, fserrors.NoRetryError(errors.New("file name is too long to be kept in a Notion caption"))
	}
	if size == 0 {
		return nil, fs.ErrorCantUploadEmptyFiles
	}
	if size < 0 {
		file, spooled, cleanup, err := spool(ctx, in)
		if err != nil {
			return nil, err
		}
		defer cleanup()
		in, size = file, spooled
		if size == 0 {
			return nil, fs.ErrorCantUploadEmptyFiles
		}
	}
	limit, err := f.workspaceLimit(ctx)
	if err != nil {
		return nil, err
	}
	if limit > 0 && size > limit {
		return nil, fserrors.NoRetryError(fmt.Errorf("%w: %d bytes, the limit is %d bytes", errTooLarge, size, limit))
	}
	_, dirID, err := f.dirCache.FindPath(ctx, remote, true)
	if err != nil {
		return nil, err
	}
	uploadID, md5sum, err := f.upload(ctx, in, name, size)
	if err != nil {
		return nil, err
	}
	caption := formatCaption(name, size, modTime, md5sum)
	if utf16Len(caption) > richTextMaxUnits {
		caption = formatCaption(name, size, modTime, "")
	}
	b, err := f.attach(ctx, dirID, uploadID, caption)
	if err != nil {
		if isStatus(err, http.StatusNotFound) || isStatus(err, http.StatusBadRequest) {
			// The page may have been moved to the trash or deleted since
			// its ID was looked up: forget it, so that the next attempt
			// looks the directory up again.
			dir, _ := dircache.SplitPath(remote)
			f.dirCache.FlushDir(dir)
		}
		return nil, err
	}
	if b.ID == "" {
		return nil, errors.New("notion attached the file but returned no block ID")
	}
	info := parseCaption(caption)
	o := &Object{fs: f, remote: remote, id: b.ID, kind: b.Type, name: name, size: info.size, modTime: info.modTime, md5: info.md5, hasMeta: true}
	if o.kind == "" {
		o.kind = "file"
	}
	if att := b.attachment(); att != nil && att.Type == "file" && att.File != nil {
		o.url, o.urlExpiry = att.File.URL, parseTime(att.File.ExpiryTime)
	}
	return o, nil
}
