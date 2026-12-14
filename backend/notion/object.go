package notion

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/fs/hash"
)

// A signed URL that has less than this left is renewed before it is used.
const urlSafetyMargin = time.Minute

// Fs returns the parent Fs
func (o *Object) Fs() fs.Info { return o.fs }

// String returns a description of the Object
func (o *Object) String() string {
	if o == nil {
		return "<nil>"
	}
	return o.remote
}

// Remote returns the remote path
func (o *Object) Remote() string { return o.remote }

// ID returns the ID of the block that holds the file
func (o *Object) ID() string { return o.id }

// Hash returns the MD5 checksum kept in the caption. It is "" for a file that
// has none: one attached by a person, or uploaded by nclone before v0.2.0.
func (o *Object) Hash(ctx context.Context, t hash.Type) (string, error) {
	if t != hash.MD5 {
		return "", hash.ErrUnsupported
	}
	return o.md5, nil
}

// Size returns the size in bytes, or -1 for an attachment that was not made
// by this backend and therefore carries no size
func (o *Object) Size() int64 { return o.size }

// ModTime returns the modification time kept in the caption, or the time the
// block was made when there is none
func (o *Object) ModTime(ctx context.Context) time.Time { return o.modTime }

// SetModTime rewrites the time in the caption; the file is not sent again.
//
// An attachment without a caption written by nclone has no time of its own
// to change, and its caption may be a person's text: rclone uploads such a
// file again instead, which replaces it.
func (o *Object) SetModTime(ctx context.Context, modTime time.Time) error {
	if !o.hasMeta {
		return fs.ErrorCantSetModTime
	}
	caption := formatCaption(o.name, o.size, modTime, o.md5)
	if _, err := o.fs.updateAttachment(ctx, o.id, o.kind, caption, ""); err != nil {
		return o.fs.explain(err)
	}
	o.modTime = captionTime(modTime)
	return nil
}

// Storable returns whether this object can be stored
func (o *Object) Storable() bool { return true }

// downloadURL returns a signed URL that is still valid, asking Notion for a
// new one when the stored one is missing, about to expire, or refused.
func (o *Object) downloadURL(ctx context.Context, renew bool) (string, error) {
	o.urlMu.Lock()
	defer o.urlMu.Unlock()
	fresh := o.urlExpiry.IsZero() || time.Until(o.urlExpiry) > urlSafetyMargin
	if !renew && o.url != "" && fresh {
		return o.url, nil
	}
	b, err := o.fs.getBlock(ctx, o.id)
	if err != nil {
		if isStatus(err, http.StatusNotFound) {
			return "", fs.ErrorObjectNotFound
		}
		return "", err
	}
	if b.InTrash || b.Archived {
		return "", fs.ErrorObjectNotFound
	}
	att := b.attachment()
	if att == nil || att.Type != "file" || att.File == nil || att.File.URL == "" {
		return "", fmt.Errorf("block %s no longer holds a file stored by Notion", o.id)
	}
	o.url, o.urlExpiry = att.File.URL, parseTime(att.File.ExpiryTime)
	return o.url, nil
}

// Open an object for read
func (o *Object) Open(ctx context.Context, options ...fs.OpenOption) (io.ReadCloser, error) {
	fs.FixRangeOption(options, o.size)
	signed, err := o.downloadURL(ctx, false)
	if err != nil {
		return nil, err
	}
	resp, err := o.fs.download(ctx, signed, options)
	if isStatus(err, http.StatusForbidden) || isStatus(err, http.StatusBadRequest) {
		// The signature may have expired earlier than announced: renew once.
		signed, err = o.downloadURL(ctx, true)
		if err != nil {
			return nil, err
		}
		resp, err = o.fs.download(ctx, signed, options)
	}
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// Update replaces the contents: the new version is attached first and the old
// block is moved to the trash only after that worked.
func (o *Object) Update(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) error {
	replacement, err := o.fs.putNew(ctx, in, o.remote, src.Size(), src.ModTime(ctx))
	if err != nil {
		return err
	}
	oldID := o.id
	if err := o.fs.trashBlock(ctx, oldID); err != nil {
		// The old version is still on the page. Withdraw the new one, so
		// that the page keeps a single attachment of this name and the
		// update can simply be repeated.
		cause := o.fs.explain(err)
		if undoErr := o.fs.trashBlock(ctx, replacement.id); undoErr != nil {
			return fserrors.FatalError(fmt.Errorf(
				"the new version was attached (block %s) but the old one (block %s) could not be removed: %w; "+
					"the page now holds both, remove one of them in Notion (withdrawing the new one failed too: %v)",
				replacement.id, oldID, cause, undoErr))
		}
		err = fmt.Errorf("could not remove the old version (block %s), so the new one was withdrawn: %w", oldID, cause)
		if isStatus(cause, http.StatusForbidden) {
			return fserrors.FatalError(err)
		}
		return err
	}
	o.urlMu.Lock()
	o.id, o.kind, o.name = replacement.id, replacement.kind, replacement.name
	o.size, o.modTime, o.md5, o.hasMeta = replacement.size, replacement.modTime, replacement.md5, replacement.hasMeta
	o.url, o.urlExpiry = replacement.url, replacement.urlExpiry
	o.urlMu.Unlock()
	return nil
}

// Remove moves the block to the trash
func (o *Object) Remove(ctx context.Context) error {
	if err := o.fs.trashBlock(ctx, o.id); err != nil {
		return o.fs.explain(err)
	}
	return nil
}
