// Tests of what v0.2.0 added: the MD5 checksum in the caption, changing the
// time, renaming and moving without sending the data again, and the status
// command.
package notion

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/rclone/rclone/backend/local" // a local source for rclone's own sync
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/hash"
	"github.com/rclone/rclone/fs/object"
	"github.com/rclone/rclone/fs/operations"
	rclonesync "github.com/rclone/rclone/fs/sync"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/DeveloperDobby/nclone/internal/notionmock"
)

const (
	pathPage     = `^/v1/pages/[^/]+$`
	pathPageMove = `^/v1/pages/[^/]+/move$`
)

// writes counts the requests that could change something in Notion.
func (e *env) writes() int {
	n := 0
	for _, r := range e.mock.Requests() {
		if r.Method != http.MethodGet {
			n++
		}
	}
	return n
}

// pageID returns the ID of the page at a path below the root page.
func (e *env) pageID(dir string) string {
	e.t.Helper()
	id := e.root
	for _, title := range strings.Split(dir, "/") {
		found := ""
		for _, b := range e.pages(id) {
			if b.Title == title {
				found = b.ID
				break
			}
		}
		require.NotEmpty(e.t, found, "no page %q in %q", title, dir)
		id = found
	}
	return id
}

func (e *env) block(pageID, id string) notionmock.Block {
	e.t.Helper()
	for _, b := range e.mock.Children(pageID) {
		if b.ID == id {
			return b
		}
	}
	e.t.Fatalf("block %s is not on page %s", id, pageID)
	return notionmock.Block{}
}

func objectInfo(remote string, size int64) fs.ObjectInfo {
	return object.NewStaticObjectInfo(remote, testTime, size, true, nil, nil)
}

func remotes(t *testing.T, entries fs.DirEntries) []string {
	t.Helper()
	var out []string
	for _, entry := range entries {
		out = append(out, entry.Remote())
	}
	return out
}

// ---------------------------------------------------------------------------
// MD5
// ---------------------------------------------------------------------------

func TestMD5IsKeptInTheCaption(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	assert.Equal(t, hash.Set(hash.MD5), f.Hashes())

	small := randomBytes(1000)
	large := randomBytes(int(2*minChunkSize + 123)) // three parts
	_, err := f.SetUploadCutoff(fs.SizeSuffix(minChunkSize))
	require.NoError(t, err)
	_, err = f.SetUploadChunkSize(fs.SizeSuffix(minChunkSize))
	require.NoError(t, err)
	e.mustPut(f, "small.txt", small)
	e.mustPut(f, "large.zip", large)
	streamed := []byte("a stream of unknown length")
	_, err = f.Put(e.ctx, strings.NewReader(string(streamed)), objectInfo("stream.txt", -1))
	require.NoError(t, err)

	want := map[string]string{"small.txt": md5Hex(small), "large.zip": md5Hex(large), "stream.txt": md5Hex(streamed)}
	entries, err := e.fs("").List(e.ctx, "")
	require.NoError(t, err)
	require.Len(t, entries, 3)
	for _, entry := range entries {
		o := entry.(*Object)
		sum, err := o.Hash(e.ctx, hash.MD5)
		require.NoError(t, err)
		assert.Equal(t, want[o.Remote()], sum, o.Remote())
		_, err = o.Hash(e.ctx, hash.SHA1)
		assert.ErrorIs(t, err, hash.ErrUnsupported)
	}

	// A caption written before v0.2.0, or none at all: no checksum, and no error.
	e.mock.AddHostedFile(e.root, "file", "old.txt", []byte("old"), "old.txt · 3 bytes · 2026-12-10T12:05:05Z")
	e.mock.AddHostedFile(e.root, "file", "manual.txt", []byte("by hand"), "")
	for _, name := range []string{"old.txt", "manual.txt"} {
		o, err := f.NewObject(e.ctx, name)
		require.NoError(t, err)
		sum, err := o.Hash(e.ctx, hash.MD5)
		require.NoError(t, err)
		assert.Equal(t, "", sum, name)
	}

	// rclone's check compares checksums without downloading anything
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "small.txt"), small, 0o600))
	local, err := fs.NewFs(e.ctx, dir)
	require.NoError(t, err)
	e.mock.ResetLog()
	require.NoError(t, operations.Check(e.ctx, &operations.CheckOpt{Fdst: f, Fsrc: local, OneWay: true}))
	assert.Equal(t, 0, e.mock.Count("", pathFiles), "nothing was downloaded")
	same := randomBytes(1000) // the same bytes as small, as the seed is the length
	same[0] ^= 0xff
	require.NoError(t, os.WriteFile(filepath.Join(dir, "small.txt"), same, 0o600))
	err = operations.Check(e.ctx, &operations.CheckOpt{Fdst: f, Fsrc: local, OneWay: true})
	require.Error(t, err, "same size, other content: only the checksum tells them apart")
}

func TestMD5IsLeftOutOfACaptionItWouldMakeTooLong(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	data := []byte("x")
	// fits without the checksum, not with it
	name := strings.Repeat("a", richTextMaxUnits-utf16Len(formatCaption("", 1<<62, testTime, ""))-4) + ".txt"
	require.LessOrEqual(t, utf16Len(formatCaption(name, 1<<62, testTime, "")), richTextMaxUnits)
	require.Greater(t, utf16Len(formatCaption(name, 1, testTime, md5Hex(data))), richTextMaxUnits)
	o := e.mustPut(f, name, data)
	sum, err := o.Hash(e.ctx, hash.MD5)
	require.NoError(t, err)
	assert.Equal(t, "", sum)
	listed, err := e.fs("").NewObject(e.ctx, name)
	require.NoError(t, err)
	assert.Equal(t, int64(1), listed.Size())
}

// ---------------------------------------------------------------------------
// Changing the time
// ---------------------------------------------------------------------------

func TestSetModTimeRewritesOnlyTheCaption(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	data := []byte("same content")
	o := e.mustPut(f, "dir/note.txt", data)
	page := e.pageID("dir")
	id := o.(*Object).ID()

	e.mock.ResetLog()
	newTime := time.Date(2020, 1, 2, 3, 4, 5, 600, time.UTC)
	require.NoError(t, o.SetModTime(e.ctx, newTime))
	assert.Equal(t, newTime.Truncate(time.Second), o.ModTime(e.ctx))
	assert.Equal(t, 1, len(e.mock.Requests()), "one request: nothing is uploaded or trashed")
	assert.Equal(t, 1, e.mock.Count(http.MethodPatch, pathBlock))

	b := e.block(page, id)
	assert.Equal(t, "note.txt · 12 bytes · 2020-01-02T03:04:05Z · md5 "+md5Hex(data), b.Caption)
	assert.Equal(t, data, b.Data)
	assert.Len(t, e.files(page), 1)

	again, err := e.fs("").NewObject(e.ctx, "dir/note.txt")
	require.NoError(t, err)
	assert.Equal(t, newTime.Truncate(time.Second), again.ModTime(e.ctx))
	assert.Equal(t, data, e.read(again))

	// An attachment a person added: its caption is theirs, so rclone has to
	// upload the file again instead.
	foreign := e.mock.AddHostedFile(e.root, "file", "manual.txt", []byte("by hand"), "my own caption")
	fo, err := f.NewObject(e.ctx, "manual.txt")
	require.NoError(t, err)
	e.mock.ResetLog()
	assert.Equal(t, fs.ErrorCantSetModTime, fo.SetModTime(e.ctx, newTime))
	assert.Empty(t, e.mock.Requests())
	assert.Equal(t, "my own caption", e.block(e.root, foreign).Caption)

	// A file moved to the trash in Notion meanwhile
	e.mock.Trash(id)
	assert.Error(t, o.SetModTime(e.ctx, testTime))
}

func TestSyncAfterTouchSendsNothingAgain(t *testing.T) {
	e := newEnv(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txt")
	require.NoError(t, os.WriteFile(file, []byte("hello"), 0o600))
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(file, old, old))
	local, err := fs.NewFs(e.ctx, dir)
	require.NoError(t, err)
	f := e.fs("dst")
	require.NoError(t, rclonesync.CopyDir(e.ctx, f, local, false))
	require.Len(t, e.mock.Uploads(), 1)

	newer := old.Add(90 * time.Minute)
	require.NoError(t, os.Chtimes(file, newer, newer))
	e.mock.ResetLog()
	require.NoError(t, rclonesync.CopyDir(e.ctx, f, local, false))
	assert.Len(t, e.mock.Uploads(), 1, "the file is not sent again")
	assert.Equal(t, 1, e.mock.Count(http.MethodPatch, pathBlock), "only its caption is rewritten")
	assert.Equal(t, 0, e.mock.Count(http.MethodDelete, "."))
	o, err := e.fs("dst").NewObject(e.ctx, "a.txt")
	require.NoError(t, err)
	assert.True(t, newer.Equal(o.ModTime(e.ctx)), "%v", o.ModTime(e.ctx))
}

// ---------------------------------------------------------------------------
// Renaming and moving files
// ---------------------------------------------------------------------------

func TestMoveRenamesWithoutUploading(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	data := randomBytes(3000)
	src := e.mustPut(f, "docs/보고서 v1.pdf", data).(*Object)
	page := e.pageID("docs")

	e.mock.ResetLog()
	moved, err := f.Move(e.ctx, src, "docs/보고서 최종.pdf")
	require.NoError(t, err)
	assert.Equal(t, 1, e.writes(), "one request changes the block")
	assert.Equal(t, 0, e.mock.Count(http.MethodPost, pathUploads))
	assert.Equal(t, "docs/보고서 최종.pdf", moved.Remote())
	assert.Equal(t, src.ID(), moved.(*Object).ID(), "the same block, renamed")
	b := e.block(page, src.ID())
	assert.Equal(t, "보고서 최종.pdf · 3000 bytes · 2026-12-10T12:05:05Z · md5 "+md5Hex(data), b.Caption)
	assert.Equal(t, "보고서 최종.pdf", b.Name, "the name Notion shows follows")
	assert.Equal(t, data, b.Data)
	sum, err := moved.Hash(e.ctx, hash.MD5)
	require.NoError(t, err)
	assert.Equal(t, md5Hex(data), sum)
	assert.Equal(t, testTime.Truncate(time.Second), moved.ModTime(e.ctx))
	assert.Equal(t, int64(3000), moved.Size())
	assert.Equal(t, data, e.read(moved))

	entries, err := e.fs("").List(e.ctx, "docs")
	require.NoError(t, err)
	assert.Equal(t, []string{"docs/보고서 최종.pdf"}, remotes(t, entries))

	// rclone's moveto takes the same way: nothing is uploaded or trashed
	e.mock.ResetLog()
	require.NoError(t, operations.MoveFile(e.ctx, f, f, "docs/final.pdf", "docs/보고서 최종.pdf"))
	assert.Equal(t, 1, e.writes())
	entries, err = e.fs("").List(e.ctx, "docs")
	require.NoError(t, err)
	assert.Equal(t, []string{"docs/final.pdf"}, remotes(t, entries))

	// A long name: the caption keeps all of it, the shown name is cut to 100
	long := strings.Repeat("가", 150) + ".pdf"
	o, err := e.fs("").NewObject(e.ctx, "docs/final.pdf")
	require.NoError(t, err)
	_, err = f.Move(e.ctx, o, "docs/"+long)
	require.NoError(t, err)
	b = e.block(page, src.ID())
	assert.True(t, strings.HasPrefix(b.Caption, long+" · 3000 bytes"))
	assert.LessOrEqual(t, utf16Len(b.Name), 100)
	assert.True(t, strings.HasSuffix(b.Name, ".pdf"))
	_, err = e.fs("").NewObject(e.ctx, "docs/"+long)
	require.NoError(t, err)
}

func TestMoveWhenNotionRefusesTheShownName(t *testing.T) {
	e := newEnv(t)
	e.mock.RejectNameUpdate = true
	f := e.fs("")
	src := e.mustPut(f, "old name.txt", []byte("data")).(*Object)
	oldShown := e.block(e.root, src.ID()).Name

	e.mock.ResetLog()
	moved, err := f.Move(e.ctx, src, "new name.txt")
	require.NoError(t, err)
	assert.Equal(t, "new name.txt", moved.Remote())
	assert.Equal(t, 2, e.mock.Count(http.MethodPatch, pathBlock), "refused with the name, then done with the caption alone")
	b := e.block(e.root, src.ID())
	assert.True(t, strings.HasPrefix(b.Caption, "new name.txt · 4 bytes · "))
	assert.Equal(t, oldShown, b.Name)
	_, err = e.fs("").NewObject(e.ctx, "new name.txt")
	require.NoError(t, err)
}

func TestMoveToAnotherPageIsCopyThenDelete(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	data := []byte("travelling")
	src := e.mustPut(f, "a/x.txt", data)
	e.mustPut(f, "b/y.txt", []byte("y"))

	e.mock.ResetLog()
	_, err := f.Move(e.ctx, src, "b/x.txt")
	assert.Equal(t, fs.ErrorCantMove, err, "Notion cannot move a block to another page")
	_, err = f.Move(e.ctx, src, "new/x.txt")
	assert.Equal(t, fs.ErrorCantMove, err)
	assert.Equal(t, 0, e.writes(), "nothing was changed, and no page was made")

	// rclone then copies and deletes
	require.NoError(t, operations.MoveFile(e.ctx, f, f, "b/x.txt", "a/x.txt"))
	got, err := e.fs("").NewObject(e.ctx, "b/x.txt")
	require.NoError(t, err)
	assert.Equal(t, data, e.read(got))
	sum, err := got.Hash(e.ctx, hash.MD5)
	require.NoError(t, err)
	assert.Equal(t, md5Hex(data), sum)
	_, err = e.fs("").NewObject(e.ctx, "a/x.txt")
	assert.Equal(t, fs.ErrorObjectNotFound, err)
}

func TestMoveLeavesOtherAttachmentsAlone(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	e.mock.AddHostedFile(e.root, "file", "manual.txt", []byte("by hand"), "a person's caption")
	o, err := f.NewObject(e.ctx, "manual.txt")
	require.NoError(t, err)
	e.mock.ResetLog()
	_, err = f.Move(e.ctx, o, "renamed.txt")
	assert.Equal(t, fs.ErrorCantMove, err, "the caption may be a person's text: rclone copies instead")
	assert.Equal(t, 0, e.writes())

	// a different token may not reach the same blocks
	mine := e.mustPut(f, "mine.txt", []byte("m"))
	other, err := e.open("", "token", "secret_anotherTokenForTests0123456789")
	require.NoError(t, err)
	_, err = other.Move(e.ctx, mine, "moved.txt")
	assert.Equal(t, fs.ErrorCantMove, err)
	assert.Equal(t, fs.ErrorCantDirMove, other.DirMove(e.ctx, f, "a", "b"))
}

// ---------------------------------------------------------------------------
// Moving directories
// ---------------------------------------------------------------------------

func TestDirMove(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	e.mustPut(f, "a/b/c.txt", []byte("c"))
	e.mustPut(f, "a/b/d/e.txt", []byte("e"))
	e.mustPut(f, "x/keep.txt", []byte("k"))
	pageB := e.pageID("a/b")
	blocksBefore := e.mock.Children(pageB)
	uploads := len(e.mock.Uploads())

	// move and rename
	e.mock.ResetLog()
	require.NoError(t, f.DirMove(e.ctx, f, "a/b", "x/y"))
	assert.Equal(t, 1, e.mock.Count(http.MethodPost, pathPageMove))
	assert.Equal(t, 1, e.mock.Count(http.MethodPatch, pathPage))
	assert.Equal(t, 2, e.writes())
	assert.Len(t, e.mock.Uploads(), uploads, "nothing is sent again")
	assert.Equal(t, pageB, e.pageID("x/y"), "the same page, moved and renamed")
	assert.Equal(t, blocksBefore, e.mock.Children(pageB), "with everything on it")

	f2 := e.fs("")
	_, err := f2.List(e.ctx, "a/b")
	assert.ErrorIs(t, err, fs.ErrorDirNotFound)
	entries, err := f2.List(e.ctx, "x/y")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"x/y/c.txt", "x/y/d"}, remotes(t, entries))
	o, err := f2.NewObject(e.ctx, "x/y/d/e.txt")
	require.NoError(t, err)
	assert.Equal(t, []byte("e"), e.read(o))
	_, err = f.List(e.ctx, "a/b")
	assert.ErrorIs(t, err, fs.ErrorDirNotFound, "the Fs that moved it forgets the old place")

	// rename only: one request
	e.mock.ResetLog()
	require.NoError(t, f.DirMove(e.ctx, f, "x/y", "x/z"))
	assert.Equal(t, 0, e.mock.Count(http.MethodPost, pathPageMove))
	assert.Equal(t, 1, e.writes())

	// move only: one request
	e.mock.ResetLog()
	require.NoError(t, f.DirMove(e.ctx, f, "x/z", "a/z"))
	assert.Equal(t, 0, e.mock.Count(http.MethodPatch, pathPage))
	assert.Equal(t, 1, e.writes())
	assert.Equal(t, pageB, e.pageID("a/z"))

	// between two Fs with other roots, as "nclone moveto notion:a/z notion:x/new/w" makes them
	e.mock.ResetLog()
	require.NoError(t, rclonesync.MoveDir(e.ctx, e.fs("x/new/w"), e.fs("a/z"), false, false))
	assert.Equal(t, pageB, e.pageID("x/new/w"))
	assert.Equal(t, 0, e.mock.Count(http.MethodPost, pathUploads))
	assert.Equal(t, 0, e.mock.Count(http.MethodDelete, "."))

	// what cannot be done
	e.mock.ResetLog()
	assert.Equal(t, fs.ErrorDirExists, f.DirMove(e.ctx, f, "x/new/w", "a"), "the destination exists")
	assert.Equal(t, fs.ErrorCantDirMove, f.DirMove(e.ctx, f, "x", "x/new/w/inside"), "into itself")
	assert.Equal(t, fs.ErrorCantDirMove, f.DirMove(e.ctx, f, "", "elsewhere"), "the root page stays")
	assert.Equal(t, fs.ErrorDirExists, f.DirMove(e.ctx, f, "x", "x"))
	assert.Equal(t, 0, e.writes(), "none of them changed anything")
	assert.False(t, e.mock.InTrash(e.root))
}

func TestDirMoveIsUndoneWhenTheRenameFails(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	e.mustPut(f, "a/b/c.txt", []byte("c"))
	e.mustPut(f, "x/k.txt", []byte("k"))
	pageA, pageB, pageX := e.pageID("a"), e.pageID("a/b"), e.pageID("x")

	e.fault(http.MethodPatch, pathPage, notionmock.Fault{Status: 400, Code: "validation_error"})
	err := f.DirMove(e.ctx, f, "a/b", "x/y")
	require.Error(t, err)
	assert.Equal(t, 2, e.mock.Count(http.MethodPost, pathPageMove), "moved, then moved back")
	assert.Equal(t, pageB, e.pageID("a/b"), "back where it was, with its old title")
	for _, p := range e.pages(pageX) {
		assert.NotEqual(t, pageB, p.ID)
	}
	assert.Len(t, e.pages(pageA), 1)
	o, err := e.fs("").NewObject(e.ctx, "a/b/c.txt")
	require.NoError(t, err)
	assert.Equal(t, []byte("c"), e.read(o))
}

func TestDirMoveWithLostAnswers(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	e.mustPut(f, "a/b/c.txt", []byte("c"))
	e.mustPut(f, "x/k.txt", []byte("k"))
	pageB := e.pageID("a/b")

	// both requests are carried out but their answers are lost: repeating
	// them is harmless, and the end state is the asked one
	e.fault(http.MethodPost, pathPageMove, notionmock.Fault{Status: 502, Apply: true})
	e.fault(http.MethodPatch, pathPage, notionmock.Fault{Drop: true, Apply: true})
	require.NoError(t, f.DirMove(e.ctx, f, "a/b", "x/y"))
	assert.Equal(t, pageB, e.pageID("x/y"))
	assert.Len(t, e.pages(e.pageID("x")), 1, "one page, not two")
	assert.Empty(t, e.pages(e.pageID("a")))
}

// ---------------------------------------------------------------------------
// backend status
// ---------------------------------------------------------------------------

func TestStatus(t *testing.T) {
	e := newEnv(t)
	f := e.fs("")
	out, err := f.Command(e.ctx, "status", nil, nil)
	require.NoError(t, err)
	r := out.(*statusReport)
	assert.True(t, r.OK)
	assert.Empty(t, r.Problems)
	assert.Equal(t, tokenStatus{Source: "token", Accepted: true}, r.Token)
	assert.Equal(t, &connectionStatus{Name: "mock connection", Type: "bot", Owner: "workspace", Workspace: "Mock workspace"}, r.Connection)
	assert.Equal(t, "5 GiB (5368709120 bytes)", r.MaxFileUploadSize)
	assert.Equal(t, rootPageStatus{ID: e.root, Reachable: true, Title: "root", URL: "https://www.notion.so/" + strings.ReplaceAll(e.root, "-", "")}, r.RootPage)
	assert.Equal(t, 0, e.writes(), "status changes nothing")
	printed, err := json.Marshal(out)
	require.NoError(t, err)
	assert.Contains(t, string(printed), `"max_file_upload_size":`)
	assert.Contains(t, string(printed), `"root_page":{`)
	assert.Contains(t, string(printed), `"problems":[]`)

	_, err = f.Command(e.ctx, "no-such-command", nil, nil)
	assert.Equal(t, fs.ErrorCommandNotFound, err)

	// the root page in the trash, or not shared with the connection
	e.mock.Trash(e.root)
	r = mustStatus(t, e, f)
	assert.False(t, r.OK)
	require.Len(t, r.Problems, 1)
	assert.Contains(t, r.Problems[0], "in the trash")
	notShared, err := e.open("", "root_page", "0123456789abcdef0123456789abcdef")
	require.NoError(t, err)
	r = mustStatus(t, e, notShared)
	require.Len(t, r.Problems, 1)
	assert.Contains(t, r.Problems[0], "Connections")
	assert.False(t, r.RootPage.Reachable)
	assert.True(t, r.Token.Accepted)
}

func mustStatus(t *testing.T, e *env, f *Fs) *statusReport {
	t.Helper()
	out, err := f.Command(e.ctx, "status", nil, nil)
	require.NoError(t, err)
	return out.(*statusReport)
}

// A token issued again and saved as "notion_token.txt.txt" by an editor while
// Windows hides extensions, with token_file still naming the old file.
func TestRejectedTokenSaysWhichFileItCameFrom(t *testing.T) {
	e := newEnv(t)
	dir := t.TempDir()
	const stale = "ntn_staleTokenThatNotionRevoked0123456789"
	tokenFile := filepath.Join(dir, "notion_token.txt")
	require.NoError(t, os.WriteFile(tokenFile, []byte(stale+"\r\n"), 0o600))
	require.NoError(t, os.WriteFile(tokenFile+".txt", []byte(testToken+"\r\n"), 0o600))
	changed := time.Date(2026, 12, 10, 20, 12, 0, 0, time.Local)
	require.NoError(t, os.Chtimes(tokenFile, changed, changed))

	f := e.fs("", "token", "", "token_file", tokenFile)
	r := mustStatus(t, e, f)
	assert.False(t, r.OK)
	assert.False(t, r.Token.Accepted)
	assert.Equal(t, "token_file", r.Token.Source)
	assert.Equal(t, tokenFile, r.Token.File)
	assert.Equal(t, "2026-12-10 20:12", r.Token.FileChanged)
	require.Len(t, r.Problems, 1)
	for _, want := range []string{"401", `"` + tokenFile + `"`, "2026-12-10 20:12", `"` + tokenFile + `.txt"`, "Windows may have hidden its extension"} {
		assert.Contains(t, r.Problems[0], want)
	}
	assert.Nil(t, r.Connection, "nothing else is asked with a refused token")

	_, listErr := f.List(e.ctx, "")
	require.Error(t, listErr)
	assert.Contains(t, listErr.Error(), `"`+tokenFile+`.txt"`, "an ordinary command gives the same hint")
	assert.Contains(t, listErr.Error(), "401")

	printed, err := json.Marshal(r)
	require.NoError(t, err)
	for _, text := range []string{string(printed), listErr.Error()} {
		assert.NotContains(t, text, stale)
		assert.NotContains(t, text, testToken)
	}

	// typed in as option token: nothing about files
	typed := e.fs("", "token", stale, "token_file", "")
	r = mustStatus(t, e, typed)
	require.Len(t, r.Problems, 1)
	assert.Contains(t, r.Problems[0], "typed in as option token")
	assert.NotContains(t, r.Problems[0], stale)
}
