package notion

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/lib/pacer"
	"github.com/rclone/rclone/lib/rest"
)

// ---------------------------------------------------------------------------
// API objects (only the fields this backend uses)
// ---------------------------------------------------------------------------

type textContent struct {
	Content string `json:"content"`
}

type richText struct {
	Type      string       `json:"type,omitempty"`
	Text      *textContent `json:"text,omitempty"`
	PlainText string       `json:"plain_text,omitempty"`
}

func plainText(items []richText) string {
	var out []byte
	for _, item := range items {
		switch {
		case item.PlainText != "":
			out = append(out, item.PlainText...)
		case item.Text != nil:
			out = append(out, item.Text.Content...)
		}
	}
	return string(out)
}

func newRichText(content string) []richText {
	return []richText{{Type: "text", Text: &textContent{Content: content}}}
}

type hostedFile struct {
	URL        string `json:"url"`
	ExpiryTime string `json:"expiry_time"`
}

type idRef struct {
	ID string `json:"id"`
}

// fileObject is the payload of file, image, video, audio and pdf blocks.
type fileObject struct {
	Type       string      `json:"type"` // "file", "external" or "file_upload"
	File       *hostedFile `json:"file,omitempty"`
	FileUpload *idRef      `json:"file_upload,omitempty"`
	Name       string      `json:"name,omitempty"`
	Caption    []richText  `json:"caption,omitempty"`
}

type childPage struct {
	Title string `json:"title"`
}

type block struct {
	Object         string      `json:"object,omitempty"`
	ID             string      `json:"id,omitempty"`
	Type           string      `json:"type"`
	CreatedTime    string      `json:"created_time,omitempty"`
	LastEditedTime string      `json:"last_edited_time,omitempty"`
	InTrash        bool        `json:"in_trash,omitempty"`
	Archived       bool        `json:"archived,omitempty"`
	File           *fileObject `json:"file,omitempty"`
	Image          *fileObject `json:"image,omitempty"`
	Video          *fileObject `json:"video,omitempty"`
	Audio          *fileObject `json:"audio,omitempty"`
	PDF            *fileObject `json:"pdf,omitempty"`
	ChildPage      *childPage  `json:"child_page,omitempty"`
}

// attachment returns the file payload of a block that holds a file, or nil.
func (b *block) attachment() *fileObject {
	switch b.Type {
	case "file":
		return b.File
	case "image":
		return b.Image
	case "video":
		return b.Video
	case "audio":
		return b.Audio
	case "pdf":
		return b.PDF
	}
	return nil
}

type blockList struct {
	Results    []block `json:"results"`
	NextCursor *string `json:"next_cursor"`
	HasMore    bool    `json:"has_more"`
}

type fileUpload struct {
	ID     string `json:"id"`
	Status string `json:"status"` // pending, uploaded, expired, failed
	// ExpiryTime is kept raw because "present and null" has a meaning of its
	// own: the upload has been attached and no longer expires.
	ExpiryTime json.RawMessage `json:"expiry_time"`
}

// attached reports whether the upload has been attached to something. The
// documentation says expiry_time becomes null after the first attachment.
func (u *fileUpload) attached() bool {
	return u.Status == "uploaded" && string(u.ExpiryTime) == "null"
}

type user struct {
	Name string `json:"name"`
	Type string `json:"type"` // "bot" for a connection token
	Bot  struct {
		Owner struct {
			Type string `json:"type"` // "workspace" or "user"
		} `json:"owner"`
		WorkspaceName   string `json:"workspace_name"`
		WorkspaceLimits struct {
			MaxFileUploadSize int64 `json:"max_file_upload_size_in_bytes"`
		} `json:"workspace_limits"`
	} `json:"bot"`
}

type pageProperty struct {
	Type  string     `json:"type"`
	Title []richText `json:"title"`
}

type page struct {
	ID         string                  `json:"id"`
	InTrash    bool                    `json:"in_trash"`
	Archived   bool                    `json:"archived"`
	URL        string                  `json:"url"`
	Properties map[string]pageProperty `json:"properties"`
}

// title returns the text of the page's title property.
func (p *page) title() string {
	for _, property := range p.Properties {
		if property.Type == "title" {
			return plainText(property.Title)
		}
	}
	return ""
}

// apiError is an error response from the Notion API.
type apiError struct {
	Status         int    `json:"status"`
	Code           string `json:"code"`
	Message        string `json:"message"`
	AdditionalData struct {
		CommittedResourceID string   `json:"committed_resource_id"`
		CommittedChildIDs   []string `json:"committed_child_ids"`
	} `json:"additional_data"`
	retryAfter time.Duration
}

// committedID returns the ID of what the server says it saved although it
// answered with an error, or "".
func (e *apiError) committedID() string {
	if e.AdditionalData.CommittedResourceID != "" {
		return e.AdditionalData.CommittedResourceID
	}
	if len(e.AdditionalData.CommittedChildIDs) > 0 {
		return e.AdditionalData.CommittedChildIDs[0]
	}
	return ""
}

func (e *apiError) Error() string {
	return fmt.Sprintf("notion API error %d %s: %s", e.Status, e.Code, e.Message)
}

// errorHandler turns an HTTP error response into an *apiError.
func errorHandler(resp *http.Response) error {
	body, err := rest.ReadBody(resp)
	if err != nil {
		body = nil
	}
	apiErr := new(apiError)
	if len(body) > 0 {
		_ = json.Unmarshal(body, apiErr)
	}
	apiErr.Status = resp.StatusCode
	if apiErr.Message == "" {
		apiErr.Message = resp.Status
	}
	if seconds, err := strconv.ParseFloat(resp.Header.Get("Retry-After"), 64); err == nil && seconds >= 0 {
		apiErr.retryAfter = time.Duration(seconds * float64(time.Second))
	}
	return apiErr
}

// errUnknownOutcome marks a failed write whose effect on the server is not
// known: the request may or may not have been applied.
type errUnknownOutcome struct {
	err error
}

func (e *errUnknownOutcome) Error() string {
	return "outcome unknown (the request may have been applied): " + e.err.Error()
}

func (e *errUnknownOutcome) Unwrap() error { return e.err }

func isStatus(err error, status int) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.Status == status
}

// ---------------------------------------------------------------------------
// Calling the API
// ---------------------------------------------------------------------------

// retryPolicy says what to do with a failure whose outcome is not known.
type retryPolicy int

const (
	// retrySafe: the request can be repeated without harm (reads, and writes
	// that leave nothing behind when duplicated).
	retrySafe retryPolicy = iota
	// retryNever: repeating could apply the change twice, so an unknown
	// outcome is returned to the caller as *errUnknownOutcome.
	retryNever
)

// shouldRetry decides whether a call is repeated by the pacer.
//
// 429, 529 and 409 mean the server did not process the request, so they are
// always retried. A 5xx answer or a transport error leaves the outcome
// unknown: that is retried only for retrySafe requests.
func shouldRetry(ctx context.Context, err error, policy retryPolicy) (bool, error) {
	if err == nil {
		return false, nil
	}
	if fserrors.ContextError(ctx, &err) {
		return false, err
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.Status == http.StatusTooManyRequests || apiErr.Status == 529:
			if apiErr.retryAfter > 0 {
				return true, pacer.RetryAfterError(err, apiErr.retryAfter)
			}
			return true, err
		case apiErr.Status == http.StatusConflict:
			return true, err
		case apiErr.Status >= 500:
			if policy == retrySafe {
				return true, err
			}
			return false, &errUnknownOutcome{err: err}
		case apiErr.Status == http.StatusUnauthorized:
			return false, fserrors.FatalError(fmt.Errorf("the Notion token was rejected (401): check the token: %w", err))
		default:
			return false, err
		}
	}
	// transport level failure
	if policy == retrySafe {
		return fserrors.ShouldRetry(err), err
	}
	return false, &errUnknownOutcome{err: err}
}

// call sends a JSON request through the pacer.
func (f *Fs) call(ctx context.Context, policy retryPolicy, method, path string, params url.Values, request, response any) error {
	opts := rest.Opts{Method: method, Path: path, Parameters: params, NoResponse: response == nil}
	return f.pacer.Call(func() (bool, error) {
		var err error
		if request == nil && method != http.MethodGet && method != http.MethodDelete {
			// a POST without a body (complete): send no body and no content type
			var resp *http.Response
			resp, err = f.srv.Call(ctx, &opts)
			if err == nil && response != nil {
				err = rest.DecodeJSON(resp, response)
			}
		} else {
			_, err = f.srv.CallJSON(ctx, &opts, request, response)
		}
		return shouldRetry(ctx, err, policy)
	})
}

func (f *Fs) getMe(ctx context.Context) (*user, error) {
	result := new(user)
	err := f.call(ctx, retrySafe, http.MethodGet, "/v1/users/me", nil, nil, result)
	return result, err
}

func (f *Fs) getPage(ctx context.Context, id string) (*page, error) {
	result := new(page)
	err := f.call(ctx, retrySafe, http.MethodGet, "/v1/pages/"+id, nil, nil, result)
	return result, err
}

func (f *Fs) getBlock(ctx context.Context, id string) (*block, error) {
	result := new(block)
	err := f.call(ctx, retrySafe, http.MethodGet, "/v1/blocks/"+id, nil, nil, result)
	return result, err
}

// listChildren returns every block directly under a page that is not in the
// trash, in page order.
func (f *Fs) listChildren(ctx context.Context, pageID string) ([]block, error) {
	var all []block
	params := url.Values{"page_size": {"100"}}
	seen := map[string]bool{}
	for {
		var result blockList
		err := f.call(ctx, retrySafe, http.MethodGet, "/v1/blocks/"+pageID+"/children", params, nil, &result)
		if err != nil {
			return nil, err
		}
		for i := range result.Results {
			if b := &result.Results[i]; !b.InTrash && !b.Archived {
				all = append(all, *b)
			}
		}
		if !result.HasMore || result.NextCursor == nil || *result.NextCursor == "" {
			return all, nil
		}
		if seen[*result.NextCursor] {
			return nil, errors.New("notion returned the same pagination cursor twice")
		}
		seen[*result.NextCursor] = true
		params.Set("start_cursor", *result.NextCursor)
	}
}

// trashBlock moves a block (or a page, by its ID) to the trash. A block that
// is gone or in the trash already counts as done.
func (f *Fs) trashBlock(ctx context.Context, id string) error {
	err := f.call(ctx, retryNever, http.MethodDelete, "/v1/blocks/"+id, nil, nil, nil)
	if err == nil || isStatus(err, http.StatusNotFound) {
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	// Look at the block: it may be in the trash, either because the request
	// did go through or because it was there before.
	current, getErr := f.getBlock(ctx, id)
	switch {
	case isStatus(getErr, http.StatusNotFound):
		return nil
	case getErr != nil:
		return err
	case current.InTrash || current.Archived:
		return nil
	}
	var unknown *errUnknownOutcome
	if errors.As(err, &unknown) {
		// confirmed still in place after an unclear answer: once more
		err = f.call(ctx, retryNever, http.MethodDelete, "/v1/blocks/"+id, nil, nil, nil)
		if err == nil || isStatus(err, http.StatusNotFound) {
			return nil
		}
	}
	return err
}

// createChildPage makes an empty page titled title under parentID.
func (f *Fs) createChildPage(ctx context.Context, parentID, title string) (string, error) {
	request := map[string]any{
		"parent": map[string]any{"type": "page_id", "page_id": parentID},
		"properties": map[string]any{
			"title": map[string]any{"title": newRichText(title)},
		},
	}
	result := new(page)
	err := f.call(ctx, retryNever, http.MethodPost, "/v1/pages", nil, request, result)
	return result.ID, err
}

// setPageTitle renames a page. Giving a page the title it has changes
// nothing, so the request is repeated freely.
func (f *Fs) setPageTitle(ctx context.Context, pageID, title string) error {
	request := map[string]any{
		"properties": map[string]any{
			"title": map[string]any{"title": newRichText(title)},
		},
	}
	return f.call(ctx, retrySafe, http.MethodPatch, "/v1/pages/"+pageID, nil, request, nil)
}

// movePage puts a page, with everything on it, under another page. Moving a
// page to where it already is changes nothing, so the request is repeated
// freely.
func (f *Fs) movePage(ctx context.Context, pageID, parentID string) error {
	request := map[string]any{
		"parent": map[string]any{"type": "page_id", "page_id": parentID},
	}
	return f.call(ctx, retrySafe, http.MethodPost, "/v1/pages/"+pageID+"/move", nil, request, nil)
}

// updateAttachment rewrites the caption of a block that holds a file and,
// when shownName is not empty, the file name Notion shows on a file block.
// Writing the same values twice changes nothing, so the request is repeated
// freely.
func (f *Fs) updateAttachment(ctx context.Context, blockID, kind, caption, shownName string) (*block, error) {
	if kind == "" {
		kind = "file"
	}
	payload := map[string]any{"caption": newRichText(caption)}
	if shownName != "" && kind == "file" {
		payload["name"] = shownName
	}
	result := new(block)
	err := f.call(ctx, retrySafe, http.MethodPatch, "/v1/blocks/"+blockID, nil, map[string]any{kind: payload}, result)
	return result, err
}

// createUpload starts a file upload. parts is 0 for a single part upload.
//
// A duplicate caused by a retry is harmless: an upload that is never attached
// simply expires after an hour.
func (f *Fs) createUpload(ctx context.Context, filename string, parts int) (string, error) {
	request := map[string]any{"mode": "single_part", "filename": filename}
	if parts > 0 {
		request["mode"] = "multi_part"
		request["number_of_parts"] = parts
	}
	result := new(fileUpload)
	err := f.call(ctx, retrySafe, http.MethodPost, "/v1/file_uploads", nil, request, result)
	if err == nil && result.ID == "" {
		err = errors.New("notion returned a file upload without an ID")
	}
	return result.ID, err
}

// sendPart sends a request body made by buildPart.
func (f *Fs) sendPart(ctx context.Context, uploadID string, payload []byte, contentType string) (*fileUpload, error) {
	length := int64(len(payload))
	result := new(fileUpload)
	err := f.pacer.Call(func() (bool, error) {
		opts := rest.Opts{
			Method:        http.MethodPost,
			Path:          "/v1/file_uploads/" + uploadID + "/send",
			Body:          bytes.NewReader(payload),
			ContentType:   contentType,
			ContentLength: &length,
		}
		_, err := f.srv.CallJSON(ctx, &opts, nil, result)
		return shouldRetry(ctx, err, retryNever)
	})
	return result, err
}

func (f *Fs) completeUpload(ctx context.Context, uploadID string) (*fileUpload, error) {
	result := new(fileUpload)
	err := f.call(ctx, retryNever, http.MethodPost, "/v1/file_uploads/"+uploadID+"/complete", nil, nil, result)
	return result, err
}

func (f *Fs) getUpload(ctx context.Context, uploadID string) (*fileUpload, error) {
	result := new(fileUpload)
	err := f.call(ctx, retrySafe, http.MethodGet, "/v1/file_uploads/"+uploadID, nil, nil, result)
	return result, err
}

// appendFileBlock attaches an upload to a page as a file block and returns
// the block that was created.
func (f *Fs) appendFileBlock(ctx context.Context, pageID, uploadID, caption string) (*block, error) {
	payload := &fileObject{Type: "file_upload", FileUpload: &idRef{ID: uploadID}}
	if caption != "" {
		payload.Caption = newRichText(caption)
	}
	request := map[string]any{
		"children": []block{{Object: "block", Type: "file", File: payload}},
	}
	var result blockList
	err := f.call(ctx, retryNever, http.MethodPatch, "/v1/blocks/"+pageID+"/children", nil, request, &result)
	if err != nil {
		return nil, err
	}
	if len(result.Results) == 0 {
		return nil, &errUnknownOutcome{err: errors.New("notion accepted the attachment but returned no block")}
	}
	return &result.Results[0], nil
}

// download opens a signed download URL. The URL carries its own signature, so
// the API token must not be sent with it.
func (f *Fs) download(ctx context.Context, rawURL string, options []fs.OpenOption) (*http.Response, error) {
	var resp *http.Response
	err := f.dlPacer.Call(func() (bool, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return false, err
		}
		fs.OpenOptionAddHTTPHeaders(req.Header, options)
		resp, err = f.plain.Do(req)
		if err != nil {
			return shouldRetry(ctx, err, retrySafe)
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return false, nil
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()
		err = &apiError{Status: resp.StatusCode, Code: "download_failed", Message: resp.Status}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return true, err
		}
		return false, err
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}
