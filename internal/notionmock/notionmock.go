// Package notionmock is an in-memory stand-in for the parts of the Notion API
// that the notion backend uses. It exists for the tests.
//
// It follows the public documentation (API version 2026-03-11) where the
// documentation is specific, and refuses requests the documentation does not
// allow: unknown body parameters, wrong sizes, wrong order of calls. Two
// behaviours were seen on the real service and are copied: a file block shows
// the file name with spaces turned into underscores, and timestamps are
// rounded to the minute. Where the real behaviour is not known, a switch
// selects between the plausible ones so that the backend can be tested
// against each; see the fields of Server.
//
// It is not Notion. Passing against it shows that the backend sends requests
// of the documented shape and handles the documented answers.
package notionmock

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

// Documented limits.
const (
	MiB           = 1024 * 1024
	SingleMax     = 20 * MiB // largest file in one request
	PartMin       = 5 * MiB  // smallest part, except the last one
	PartMax       = 20 * MiB // largest part
	MaxParts      = 10000
	FilenameMax   = 900  // bytes
	RichTextMax   = 2000 // UTF-16 code units in one text item
	PageSizeMax   = 100
	ChildrenMax   = 100
	uploadTTL     = time.Hour
	defaultURLTTL = time.Hour
)

// SupportedExtensions is the documented list of file types the upload API
// accepts ("Working with files and media", read in October 2026).
var SupportedExtensions = func() map[string]bool {
	list := ".aac .adts .mid .midi .mp3 .mpga .m4a .m4b .mp4 .oga .ogg .opus .wav .wma .weba .flac " +
		".pdf .txt .csv .json .js .ts .tsx .py .doc .dot .docx .dotx .xls .xlt .xla .xlsx .xltx " +
		".ppt .pot .pps .ppa .pptx .potx .rtf .md .markdown .html .htm .epub .xml .css .odt .ods " +
		".odp .ics .yaml .yml .tsv .zip .gz .gzip .tar .7z .bz2 .rar " +
		".gif .heic .jpeg .jpg .png .svg .tif .tiff .webp .ico .bmp .avif .apng " +
		".amv .asf .wmv .avi .f4v .flv .gifv .m4v .mkv .webm .mov .qt .mpeg .ogv .3gp .3g2 " +
		".dwg .dxf .dwf .rvt .rfa .fbx .3dm .step .stp .iges .igs .stl .obj .3mf .gltf .glb .dae .usdz"
	set := map[string]bool{}
	for _, ext := range strings.Fields(list) {
		set[ext] = true
	}
	return set
}()

// Request is one logged API or download request.
type Request struct {
	Method string
	Path   string
	Query  string
}

// Fault makes matching requests fail.
type Fault struct {
	Method  string         // "" matches any method
	Pattern *regexp.Regexp // matched against the URL path
	Status  int            // HTTP status to answer with (ignored when Drop is set)
	Code    string         // error code in the body; a default is chosen when empty
	// Apply carries the request out before failing, which is how a lost
	// answer looks to the client.
	Apply bool
	// Drop closes the connection instead of answering.
	Drop bool
	// Committed adds additional_data.committed_child_ids to the error body
	// (only meaningful with Apply on an append).
	Committed  bool
	RetryAfter string // Retry-After header value
	Skip       int    // let this many matching requests pass first
	Times      int    // then fail this many
}

type node struct {
	id       string
	parent   string
	kind     string // child_page, file, image, video, audio, pdf, paragraph
	children []string
	inTrash  bool
	created  time.Time
	edited   time.Time

	title string // child_page

	text string // paragraph

	// attachments
	hosted      bool // stored by Notion (false: external link)
	uploadID    string
	name        string
	caption     string
	externalURL string
}

type upload struct {
	id          string
	mode        string
	filename    string
	hasFilename bool
	total       int
	parts       map[int][]byte
	content     []byte
	status      string // pending, uploaded, failed
	created     time.Time
	attached    bool
	partNames   []string
	resent      bool
}

type signature struct {
	blockID string
	expires time.Time
}

// Server is the mock. Set the exported fields before the first request.
type Server struct {
	// Token is the API token the server accepts.
	Token string
	// MaxUpload is the workspace file size limit (5 MiB on a free workspace).
	MaxUpload int64
	// StrictTypes refuses file names whose extension is not a documented
	// file type, as the documentation says the real service does.
	StrictTypes bool
	// TrashedDeleteFails answers 400 when a block that is already in the
	// trash is deleted again; otherwise such a delete succeeds.
	TrashedDeleteFails bool
	// ListTrashed makes listings include blocks in the trash, marked as such;
	// otherwise they are left out.
	ListTrashed bool
	// RejectPartResend answers 400 when a part number is sent a second time;
	// otherwise the later data replaces the earlier.
	RejectPartResend bool
	// RejectNameUpdate answers 400 when an update of a file block sets its
	// name; otherwise the name is changed as documented.
	RejectNameUpdate bool
	// URLTTL is how long a signed download URL works.
	URLTTL time.Duration
	// AnnouncedURLTTL is the lifetime reported in expiry_time. Zero means
	// the same as URLTTL.
	AnnouncedURLTTL time.Duration
	// Now is the clock; it defaults to time.Now.
	Now func() time.Time

	mu         sync.Mutex
	nodes      map[string]*node
	uploads    map[string]*upload
	signatures map[string]signature
	faults     []*Fault
	requests   []Request
	authOnFile int
	fieldOrder [][]string
	http       *httptest.Server
}

// New starts a mock that accepts token.
func New(token string) *Server {
	s := &Server{
		Token:            token,
		MaxUpload:        5 * 1024 * MiB,
		StrictTypes:      true,
		RejectPartResend: true,
		URLTTL:           defaultURLTTL,
		Now:              time.Now,
		nodes:            map[string]*node{},
		uploads:          map[string]*upload{},
		signatures:       map[string]signature{},
	}
	s.http = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// URL is the base URL to use as api_url.
func (s *Server) URL() string { return s.http.URL }

// Close stops the server.
func (s *Server) Close() { s.http.Close() }

// ---------------------------------------------------------------------------
// Test helpers: building and inspecting state
// ---------------------------------------------------------------------------

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func canonicalID(id string) string {
	compact := strings.ToLower(strings.ReplaceAll(id, "-", ""))
	if len(compact) != 32 {
		return id
	}
	return compact[0:8] + "-" + compact[8:12] + "-" + compact[12:16] + "-" + compact[16:20] + "-" + compact[20:32]
}

func (s *Server) addNode(n *node) *node {
	n.id = newID()
	n.created = s.Now()
	n.edited = n.created
	s.nodes[n.id] = n
	if parent := s.nodes[n.parent]; parent != nil {
		parent.children = append(parent.children, n.id)
		parent.edited = n.created
	}
	return n
}

// AddPage makes a top level page that is shared with the token.
func (s *Server) AddPage(title string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addNode(&node{kind: "child_page", title: title}).id
}

// AddChildPage makes a page inside another page.
func (s *Server) AddChildPage(parentID, title string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addNode(&node{kind: "child_page", parent: parentID, title: title}).id
}

// AddParagraph puts a text block on a page.
func (s *Server) AddParagraph(pageID, text string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addNode(&node{kind: "paragraph", parent: pageID, text: text}).id
}

// AddExternalFile puts a file block on a page that links to a file elsewhere.
func (s *Server) AddExternalFile(pageID, name, externalURL string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addNode(&node{kind: "file", parent: pageID, name: name, externalURL: externalURL}).id
}

// AddHostedFile puts a Notion hosted attachment on a page, the way a person
// does in the app: kind is file, image, video, audio or pdf, and there is no
// caption unless one is given.
func (s *Server) AddHostedFile(pageID, kind, name string, data []byte, caption string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := &upload{id: newID(), mode: "single_part", filename: name, hasFilename: true, status: "uploaded",
		content: append([]byte(nil), data...), created: s.Now(), attached: true}
	s.uploads[u.id] = u
	return s.addNode(&node{kind: kind, parent: pageID, hosted: true, uploadID: u.id, name: name, caption: caption}).id
}

// Block describes a block for assertions.
type Block struct {
	ID      string
	Kind    string
	Title   string // child_page
	Name    string // attachments: the name Notion shows
	Caption string
	Text    string // paragraph
	Hosted  bool
	Data    []byte // hosted attachments
	InTrash bool
}

func (s *Server) describe(n *node) Block {
	b := Block{ID: n.id, Kind: n.kind, Title: n.title, Name: n.name, Caption: n.caption, Text: n.text, Hosted: n.hosted, InTrash: n.inTrash}
	if u := s.uploads[n.uploadID]; u != nil {
		b.Data = u.content
	}
	return b
}

// Children returns the blocks on a page that are not in the trash.
func (s *Server) Children(pageID string) []Block {
	var out []Block
	for _, b := range s.AllChildren(pageID) {
		if !b.InTrash {
			out = append(out, b)
		}
	}
	return out
}

// AllChildren returns the blocks on a page, trashed ones included.
func (s *Server) AllChildren(pageID string) []Block {
	s.mu.Lock()
	defer s.mu.Unlock()
	parent := s.nodes[canonicalID(pageID)]
	if parent == nil {
		return nil
	}
	var out []Block
	for _, id := range parent.children {
		out = append(out, s.describe(s.nodes[id]))
	}
	return out
}

// Tree describes a page and everything below it, for inspection from outside
// a test: titles, attachment names, captions, sizes and checksums.
func (s *Server) Tree(pageID string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tree(s.nodes[canonicalID(pageID)])
}

func (s *Server) tree(n *node) map[string]any {
	if n == nil {
		return nil
	}
	out := map[string]any{"id": n.id, "kind": n.kind, "in_trash": n.inTrash}
	switch n.kind {
	case "child_page":
		out["title"] = n.title
		children := []map[string]any{}
		for _, id := range n.children {
			children = append(children, s.tree(s.nodes[id]))
		}
		out["children"] = children
	case "paragraph":
		out["text"] = n.text
	default:
		out["name"], out["caption"], out["hosted"] = n.name, n.caption, n.hosted
		if u := s.uploads[n.uploadID]; u != nil {
			sum := sha256.Sum256(u.content)
			out["size"], out["sha256"], out["upload_mode"] = len(u.content), hex.EncodeToString(sum[:]), u.mode
		}
	}
	return out
}

// Trash moves a block or page to the trash, as a person does in the app.
func (s *Server) Trash(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := s.nodes[canonicalID(id)]; n != nil {
		n.inTrash = true
	}
}

// InTrash reports whether a block or page is in the trash.
func (s *Server) InTrash(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.nodes[canonicalID(id)]
	return n != nil && n.inTrash
}

// Upload describes a file upload for assertions.
type Upload struct {
	ID        string
	Mode      string
	Filename  string
	Status    string
	Attached  bool
	Parts     int
	Size      int
	PartNames []string
}

// Uploads returns every file upload created so far.
func (s *Server) Uploads() []Upload {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Upload
	for _, u := range s.uploads {
		out = append(out, Upload{ID: u.id, Mode: u.mode, Filename: u.filename, Status: s.uploadStatus(u),
			Attached: u.attached, Parts: u.total, Size: len(u.content), PartNames: append([]string(nil), u.partNames...)})
	}
	return out
}

// ExpireUpload makes an upload that is not attached yet count as expired.
func (s *Server) ExpireUpload(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.uploads[id]; u != nil {
		u.created = u.created.Add(-2 * uploadTTL)
	}
}

// ExpireURLs makes every download URL issued so far stop working.
func (s *Server) ExpireURLs() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.signatures = map[string]signature{}
}

// AddFault registers a fault.
func (s *Server) AddFault(f Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f.Times == 0 {
		f.Times = 1
	}
	s.faults = append(s.faults, &f)
}

// ClearFaults removes all faults.
func (s *Server) ClearFaults() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults = nil
}

// Requests returns the log of requests.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// ResetLog empties the request log.
func (s *Server) ResetLog() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = nil
}

// Count returns how many logged requests match.
func (s *Server) Count(method, pattern string) int {
	re := regexp.MustCompile(pattern)
	count := 0
	for _, r := range s.Requests() {
		if (method == "" || r.Method == method) && re.MatchString(r.Path) {
			count++
		}
	}
	return count
}

// TokenSentToFileStore returns how many download requests carried an
// Authorization header. It must stay 0: the token is for the API only.
func (s *Server) TokenSentToFileStore() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.authOnFile
}

// FieldOrders returns, for each send request, the names of the form fields
// in the order they arrived.
func (s *Server) FieldOrders() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]string(nil), s.fieldOrder...)
}

// ---------------------------------------------------------------------------
// HTTP
// ---------------------------------------------------------------------------

type apiError struct {
	status  int
	code    string
	message string
	extra   map[string]any
}

func fail(status int, code, format string, args ...any) *apiError {
	return &apiError{status: status, code: code, message: fmt.Sprintf(format, args...)}
}

func invalid(format string, args ...any) *apiError {
	return fail(http.StatusBadRequest, "validation_error", format, args...)
}

func notFound(what, id string) *apiError {
	return fail(http.StatusNotFound, "object_not_found",
		"Could not find %s with ID: %s. Make sure the relevant pages and databases are shared with your integration.", what, id)
}

func defaultCode(status int) string {
	switch status {
	case 409:
		return "conflict_error"
	case 429:
		return "rate_limited"
	case 500:
		return "internal_server_error"
	case 502:
		return "bad_gateway"
	case 503:
		return "service_unavailable"
	case 504:
		return "gateway_timeout"
	case 529:
		return "service_overload"
	}
	return "error"
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	data, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func writeError(w http.ResponseWriter, e *apiError) {
	body := map[string]any{"object": "error", "status": e.status, "code": e.code, "message": e.message}
	if e.extra != nil {
		body["additional_data"] = e.extra
	}
	writeJSON(w, e.status, body)
}

func dropConnection(w http.ResponseWriter) {
	if hijacker, ok := w.(http.Hijacker); ok {
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

func (s *Server) takeFault(method, urlPath string) *Fault {
	for _, f := range s.faults {
		if f.Times <= 0 || (f.Method != "" && f.Method != method) || !f.Pattern.MatchString(urlPath) {
			continue
		}
		if f.Skip > 0 {
			f.Skip--
			continue
		}
		f.Times--
		return f
	}
	return nil
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "could not read the request body", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery})

	fault := s.takeFault(r.Method, r.URL.Path)
	if fault != nil && !fault.Apply {
		s.answerFault(w, fault, nil)
		return
	}

	if strings.HasPrefix(r.URL.Path, "/files/") {
		if fault != nil {
			s.answerFault(w, fault, nil)
			return
		}
		s.serveFile(w, r)
		return
	}

	var result any
	apiErr := s.checkAPIHeaders(r)
	if apiErr == nil {
		result, apiErr = s.route(r, body)
	}
	if fault != nil {
		// the request was carried out (unless it was invalid), the answer is lost
		s.answerFault(w, fault, result)
		return
	}
	if apiErr != nil {
		writeError(w, apiErr)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) answerFault(w http.ResponseWriter, f *Fault, result any) {
	if f.Drop {
		dropConnection(w)
		return
	}
	code := f.Code
	if code == "" {
		code = defaultCode(f.Status)
	}
	e := &apiError{status: f.Status, code: code, message: "injected fault"}
	if f.Committed {
		if list, ok := result.(map[string]any); ok {
			var ids []string
			if blocks, ok := list["results"].([]map[string]any); ok {
				for _, b := range blocks {
					ids = append(ids, b["id"].(string))
				}
			}
			e.extra = map[string]any{"committed_child_ids": ids}
		}
	}
	if f.RetryAfter != "" {
		w.Header().Set("Retry-After", f.RetryAfter)
	}
	writeError(w, e)
}

func (s *Server) checkAPIHeaders(r *http.Request) *apiError {
	if r.Header.Get("Authorization") != "Bearer "+s.Token {
		return fail(http.StatusUnauthorized, "unauthorized", "API token is invalid.")
	}
	if r.Header.Get("Notion-Version") == "" {
		return fail(http.StatusBadRequest, "missing_version", "Notion-Version header failed validation: Notion-Version header should be defined, instead was `undefined`.")
	}
	return nil
}

func (s *Server) route(r *http.Request, body []byte) (any, *apiError) {
	segments := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(segments) < 2 || segments[0] != "v1" {
		return nil, fail(http.StatusBadRequest, "invalid_request_url", "Invalid request URL.")
	}
	rest := segments[1:]
	switch {
	case r.Method == http.MethodGet && len(rest) == 2 && rest[0] == "users" && rest[1] == "me":
		return s.getMe(), nil
	case r.Method == http.MethodGet && len(rest) == 2 && rest[0] == "pages":
		return s.getPage(rest[1])
	case r.Method == http.MethodPost && len(rest) == 1 && rest[0] == "pages":
		return s.createPage(r, body)
	case r.Method == http.MethodPatch && len(rest) == 2 && rest[0] == "pages":
		return s.updatePage(rest[1], r, body)
	case r.Method == http.MethodPost && len(rest) == 3 && rest[0] == "pages" && rest[2] == "move":
		return s.movePage(rest[1], r, body)
	case r.Method == http.MethodGet && len(rest) == 2 && rest[0] == "blocks":
		return s.getBlock(rest[1])
	case r.Method == http.MethodPatch && len(rest) == 2 && rest[0] == "blocks":
		return s.updateBlock(rest[1], r, body)
	case r.Method == http.MethodDelete && len(rest) == 2 && rest[0] == "blocks":
		return s.deleteBlock(rest[1])
	case r.Method == http.MethodGet && len(rest) == 3 && rest[0] == "blocks" && rest[2] == "children":
		return s.listChildren(rest[1], r.URL.Query())
	case r.Method == http.MethodPatch && len(rest) == 3 && rest[0] == "blocks" && rest[2] == "children":
		return s.appendChildren(rest[1], r, body)
	case r.Method == http.MethodPost && len(rest) == 1 && rest[0] == "file_uploads":
		return s.createUpload(r, body)
	case r.Method == http.MethodGet && len(rest) == 2 && rest[0] == "file_uploads":
		return s.getUpload(rest[1])
	case r.Method == http.MethodPost && len(rest) == 3 && rest[0] == "file_uploads" && rest[2] == "send":
		return s.sendUpload(rest[1], r, body)
	case r.Method == http.MethodPost && len(rest) == 3 && rest[0] == "file_uploads" && rest[2] == "complete":
		return s.completeUpload(rest[1], body)
	}
	return nil, fail(http.StatusBadRequest, "invalid_request_url", "Invalid request URL.")
}

func decodeObject(r *http.Request, body []byte) (map[string]json.RawMessage, *apiError) {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/json" {
		return nil, fail(http.StatusBadRequest, "invalid_json", "Content-Type must be application/json.")
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(body, &object); err != nil || object == nil {
		return nil, fail(http.StatusBadRequest, "invalid_json", "Error parsing JSON body.")
	}
	return object, nil
}

func onlyKeys(object map[string]json.RawMessage, where string, allowed ...string) *apiError {
	for key := range object {
		ok := false
		for _, a := range allowed {
			if key == a {
				ok = true
			}
		}
		if !ok {
			return invalid("body failed validation: %s.%s should be not present, instead was defined.", where, key)
		}
	}
	return nil
}

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

// parseRichText reads [{"type":"text","text":{"content":"..."}}].
func parseRichText(raw json.RawMessage, where string) (string, *apiError) {
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return "", invalid("body failed validation: %s should be an array.", where)
	}
	if len(items) > 100 {
		return "", invalid("body failed validation: %s.length should be ≤ `100`.", where)
	}
	var out strings.Builder
	for i, item := range items {
		if e := onlyKeys(item, fmt.Sprintf("%s[%d]", where, i), "type", "text", "annotations"); e != nil {
			return "", e
		}
		if rawType, ok := item["type"]; ok {
			var kind string
			if json.Unmarshal(rawType, &kind) != nil || kind != "text" {
				return "", invalid("body failed validation: %s[%d].type should be `\"text\"` in this mock.", where, i)
			}
		}
		var text struct {
			Content *string         `json:"content"`
			Link    json.RawMessage `json:"link"`
		}
		if json.Unmarshal(item["text"], &text) != nil || text.Content == nil {
			return "", invalid("body failed validation: %s[%d].text.content should be defined.", where, i)
		}
		if utf16Len(*text.Content) > RichTextMax {
			return "", invalid("body failed validation: %s[%d].text.content.length should be ≤ `%d`, instead was `%d`.", where, i, RichTextMax, utf16Len(*text.Content))
		}
		out.WriteString(*text.Content)
	}
	return out.String(), nil
}

func richText(content string) []map[string]any {
	if content == "" {
		return []map[string]any{}
	}
	return []map[string]any{{
		"type":        "text",
		"text":        map[string]any{"content": content, "link": nil},
		"annotations": map[string]any{"bold": false, "italic": false, "strikethrough": false, "underline": false, "code": false, "color": "default"},
		"plain_text":  content,
		"href":        nil,
	}}
}

// stamp formats a time the way Notion does: rounded down to the minute.
func stamp(t time.Time) string {
	return t.UTC().Truncate(time.Minute).Format("2006-01-02T15:04:05.000Z")
}

// ---------------------------------------------------------------------------
// Users, pages
// ---------------------------------------------------------------------------

func (s *Server) getMe() map[string]any {
	return map[string]any{
		"object": "user", "id": "00000000-0000-4000-8000-000000000001", "name": "mock connection", "avatar_url": nil, "type": "bot",
		"bot": map[string]any{
			"owner":            map[string]any{"type": "workspace", "workspace": true},
			"workspace_name":   "Mock workspace",
			"workspace_limits": map[string]any{"max_file_upload_size_in_bytes": s.MaxUpload},
		},
	}
}

func (s *Server) pageObject(n *node) map[string]any {
	parent := map[string]any{"type": "workspace", "workspace": true}
	if n.parent != "" {
		parent = map[string]any{"type": "page_id", "page_id": n.parent}
	}
	return map[string]any{
		"object": "page", "id": n.id, "created_time": stamp(n.created), "last_edited_time": stamp(n.edited),
		"in_trash": n.inTrash, "archived": n.inTrash, "parent": parent,
		"url":        "https://www.notion.so/" + strings.ReplaceAll(n.id, "-", ""),
		"properties": map[string]any{"title": map[string]any{"id": "title", "type": "title", "title": richText(n.title)}},
	}
}

func (s *Server) getPage(id string) (any, *apiError) {
	n := s.nodes[canonicalID(id)]
	if n == nil || n.kind != "child_page" {
		return nil, notFound("page", id)
	}
	return s.pageObject(n), nil
}

func (s *Server) createPage(r *http.Request, body []byte) (any, *apiError) {
	object, e := decodeObject(r, body)
	if e != nil {
		return nil, e
	}
	if e := onlyKeys(object, "body", "parent", "properties", "children", "icon", "cover"); e != nil {
		return nil, e
	}
	var parent struct {
		Type   string `json:"type"`
		PageID string `json:"page_id"`
	}
	if json.Unmarshal(object["parent"], &parent) != nil || parent.PageID == "" || (parent.Type != "" && parent.Type != "page_id") {
		return nil, invalid("body failed validation: body.parent.page_id should be defined (this mock only makes pages inside pages).")
	}
	parentNode := s.nodes[canonicalID(parent.PageID)]
	if parentNode == nil || parentNode.kind != "child_page" {
		return nil, notFound("page", parent.PageID)
	}
	if parentNode.inTrash {
		return nil, invalid("Can't edit block that is archived. You must unarchive the block before editing.")
	}
	var properties map[string]json.RawMessage
	if json.Unmarshal(object["properties"], &properties) != nil || properties == nil {
		return nil, invalid("body failed validation: body.properties should be defined.")
	}
	if e := onlyKeys(properties, "body.properties", "title"); e != nil {
		return nil, e
	}
	var titleProperty map[string]json.RawMessage
	if json.Unmarshal(properties["title"], &titleProperty) != nil || titleProperty["title"] == nil {
		return nil, invalid("body failed validation: body.properties.title.title should be defined.")
	}
	title, e := parseRichText(titleProperty["title"], "body.properties.title.title")
	if e != nil {
		return nil, e
	}
	n := s.addNode(&node{kind: "child_page", parent: parentNode.id, title: title})
	return s.pageObject(n), nil
}

// updatePage changes a page's title, the one property a page inside a page
// has. Other changes are not made by this mock.
func (s *Server) updatePage(id string, r *http.Request, body []byte) (any, *apiError) {
	object, e := decodeObject(r, body)
	if e != nil {
		return nil, e
	}
	n := s.nodes[canonicalID(id)]
	if n == nil || n.kind != "child_page" {
		return nil, notFound("page", id)
	}
	if e := onlyKeys(object, "body", "properties"); e != nil {
		return nil, e
	}
	if n.inTrash {
		return nil, invalid("Can't edit page that is archived. You must unarchive the page before editing.")
	}
	var properties map[string]json.RawMessage
	if json.Unmarshal(object["properties"], &properties) != nil || properties == nil {
		return nil, invalid("body failed validation: body.properties should be an object.")
	}
	if e := onlyKeys(properties, "body.properties", "title"); e != nil {
		return nil, e
	}
	var titleProperty map[string]json.RawMessage
	if json.Unmarshal(properties["title"], &titleProperty) != nil || titleProperty["title"] == nil {
		return nil, invalid("body failed validation: body.properties.title.title should be defined.")
	}
	if e := onlyKeys(titleProperty, "body.properties.title", "title", "type", "id"); e != nil {
		return nil, e
	}
	title, e := parseRichText(titleProperty["title"], "body.properties.title.title")
	if e != nil {
		return nil, e
	}
	n.title, n.edited = title, s.Now()
	return s.pageObject(n), nil
}

// movePage puts a page under another page ("Move a page"). A page cannot go
// into itself or below itself.
func (s *Server) movePage(id string, r *http.Request, body []byte) (any, *apiError) {
	object, e := decodeObject(r, body)
	if e != nil {
		return nil, e
	}
	n := s.nodes[canonicalID(id)]
	if n == nil || n.kind != "child_page" {
		return nil, notFound("page", id)
	}
	if e := onlyKeys(object, "body", "parent"); e != nil {
		return nil, e
	}
	var parent map[string]json.RawMessage
	if json.Unmarshal(object["parent"], &parent) != nil || parent == nil {
		return nil, invalid("body failed validation: body.parent should be defined.")
	}
	if e := onlyKeys(parent, "body.parent", "type", "page_id"); e != nil {
		return nil, e
	}
	var kind, pageID string
	if json.Unmarshal(parent["type"], &kind) != nil || kind != "page_id" || json.Unmarshal(parent["page_id"], &pageID) != nil || pageID == "" {
		return nil, invalid("body failed validation: body.parent.page_id should be defined (this mock moves pages only under pages).")
	}
	target := s.nodes[canonicalID(pageID)]
	if target == nil || target.kind != "child_page" {
		return nil, notFound("page", pageID)
	}
	if n.inTrash || target.inTrash {
		return nil, invalid("Can't edit page that is archived. You must unarchive the page before editing.")
	}
	for p := target; p != nil; p = s.nodes[p.parent] {
		if p.id == n.id {
			return nil, invalid("A page can't be moved into itself or into one of its own sub pages.")
		}
	}
	if n.parent != target.id {
		now := s.Now()
		if old := s.nodes[n.parent]; old != nil {
			for i, childID := range old.children {
				if childID == n.id {
					old.children = append(old.children[:i:i], old.children[i+1:]...)
					break
				}
			}
			old.edited = now
		}
		target.children = append(target.children, n.id)
		n.parent, n.edited, target.edited = target.id, now, now
	}
	return s.pageObject(n), nil
}

// ---------------------------------------------------------------------------
// Blocks
// ---------------------------------------------------------------------------

func (s *Server) signedURL(n *node) (string, string) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err)
	}
	sig := hex.EncodeToString(raw[:])
	now := s.Now()
	s.signatures[sig] = signature{blockID: n.id, expires: now.Add(s.URLTTL)}
	announced := s.AnnouncedURLTTL
	if announced == 0 {
		announced = s.URLTTL
	}
	link := fmt.Sprintf("%s/files/%s/%s?X-Mock-Signature=%s", s.http.URL, n.id, url.PathEscape(n.name), sig)
	return link, now.Add(announced).UTC().Format("2006-01-02T15:04:05.000Z")
}

func (s *Server) blockObject(n *node) map[string]any {
	parent := map[string]any{"type": "workspace", "workspace": true}
	if n.parent != "" {
		parent = map[string]any{"type": "page_id", "page_id": n.parent}
	}
	b := map[string]any{
		"object": "block", "id": n.id, "parent": parent,
		"created_time": stamp(n.created), "last_edited_time": stamp(n.edited),
		"has_children": len(n.children) > 0, "in_trash": n.inTrash, "archived": n.inTrash,
		"type": n.kind,
	}
	switch n.kind {
	case "child_page":
		b["child_page"] = map[string]any{"title": n.title}
	case "paragraph":
		b["paragraph"] = map[string]any{"rich_text": richText(n.text), "color": "default"}
	default:
		payload := map[string]any{"caption": richText(n.caption)}
		if n.hosted {
			link, expiry := s.signedURL(n)
			payload["type"] = "file"
			payload["file"] = map[string]any{"url": link, "expiry_time": expiry}
		} else {
			payload["type"] = "external"
			payload["external"] = map[string]any{"url": n.externalURL}
		}
		if n.kind == "file" {
			payload["name"] = n.name
		}
		b[n.kind] = payload
	}
	return b
}

func (s *Server) getBlock(id string) (any, *apiError) {
	n := s.nodes[canonicalID(id)]
	if n == nil {
		return nil, notFound("block", id)
	}
	return s.blockObject(n), nil
}

func (s *Server) deleteBlock(id string) (any, *apiError) {
	n := s.nodes[canonicalID(id)]
	if n == nil {
		return nil, notFound("block", id)
	}
	if n.inTrash && s.TrashedDeleteFails {
		return nil, invalid("Can't edit block that is archived. You must unarchive the block before editing.")
	}
	n.inTrash = true
	n.edited = s.Now()
	return s.blockObject(n), nil
}

// updateBlock changes the caption of an attachment and, on a file block, the
// name Notion shows ("Update a block"). The body names the block's type.
func (s *Server) updateBlock(id string, r *http.Request, body []byte) (any, *apiError) {
	object, e := decodeObject(r, body)
	if e != nil {
		return nil, e
	}
	n := s.nodes[canonicalID(id)]
	if n == nil {
		return nil, notFound("block", id)
	}
	switch n.kind {
	case "file", "image", "video", "audio", "pdf":
	default:
		return nil, invalid("this mock updates only blocks that hold a file, not %s blocks.", n.kind)
	}
	if e := onlyKeys(object, "body", n.kind); e != nil {
		return nil, e
	}
	if n.inTrash {
		return nil, invalid("Can't edit block that is archived. You must unarchive the block before editing.")
	}
	var payload map[string]json.RawMessage
	if json.Unmarshal(object[n.kind], &payload) != nil || payload == nil {
		return nil, invalid("body failed validation: body.%s should be an object.", n.kind)
	}
	allowed := []string{"caption"}
	if n.kind == "file" && !s.RejectNameUpdate {
		allowed = append(allowed, "name")
	}
	if e := onlyKeys(payload, "body."+n.kind, allowed...); e != nil {
		return nil, e
	}
	caption, name := n.caption, n.name
	if payload["caption"] != nil {
		if caption, e = parseRichText(payload["caption"], "body."+n.kind+".caption"); e != nil {
			return nil, e
		}
	}
	if payload["name"] != nil {
		if json.Unmarshal(payload["name"], &name) != nil || name == "" || utf16Len(name) > 100 {
			return nil, invalid("body failed validation: body.file.name.length should be between 1 and 100.")
		}
	}
	n.caption, n.name, n.edited = caption, name, s.Now()
	return s.blockObject(n), nil
}

func (s *Server) listChildren(id string, query url.Values) (any, *apiError) {
	parent := s.nodes[canonicalID(id)]
	if parent == nil {
		return nil, notFound("block", id)
	}
	for key := range query {
		if key != "page_size" && key != "start_cursor" {
			return nil, invalid("query failed validation: query.%s should be not present.", key)
		}
	}
	pageSize := PageSizeMax
	if raw := query.Get("page_size"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > PageSizeMax {
			return nil, invalid("query failed validation: query.page_size should be between 1 and %d.", PageSizeMax)
		}
		pageSize = n
	}
	var visible []*node
	for _, childID := range parent.children {
		if child := s.nodes[childID]; !child.inTrash || s.ListTrashed {
			visible = append(visible, child)
		}
	}
	start := 0
	if cursor := query.Get("start_cursor"); cursor != "" {
		start = -1
		for i, child := range visible {
			if child.id == canonicalID(cursor) {
				start = i
			}
		}
		if start < 0 {
			return nil, invalid("The start_cursor provided is invalid: %s", cursor)
		}
	}
	end := min(start+pageSize, len(visible))
	results := []map[string]any{}
	for _, child := range visible[start:end] {
		results = append(results, s.blockObject(child))
	}
	var next any
	if end < len(visible) {
		next = visible[end].id
	}
	return map[string]any{"object": "list", "results": results, "next_cursor": next, "has_more": end < len(visible), "type": "block", "block": map[string]any{}}, nil
}

var mediaExtensions = map[string]string{
	"image": ".gif .heic .jpeg .jpg .png .svg .tif .tiff .webp .ico .bmp .avif .apng",
	"audio": ".aac .adts .mid .midi .mp3 .mpga .m4a .m4b .mp4 .oga .ogg .opus .wav .wma .weba .flac",
	"video": ".amv .asf .wmv .avi .f4v .flv .gifv .m4v .mp4 .mkv .webm .mov .qt .mpeg .ogv .3gp .3g2",
	"pdf":   ".pdf",
}

func (s *Server) appendChildren(id string, r *http.Request, body []byte) (any, *apiError) {
	object, e := decodeObject(r, body)
	if e != nil {
		return nil, e
	}
	parent := s.nodes[canonicalID(id)]
	if parent == nil {
		return nil, notFound("block", id)
	}
	if e := onlyKeys(object, "body", "children", "after", "position"); e != nil {
		return nil, e
	}
	if object["after"] != nil || object["position"] != nil {
		return nil, invalid("this mock only appends at the end of the page.")
	}
	if parent.inTrash {
		return nil, invalid("Can't edit block that is archived. You must unarchive the block before editing.")
	}
	var children []map[string]json.RawMessage
	if json.Unmarshal(object["children"], &children) != nil || len(children) < 1 || len(children) > ChildrenMax {
		return nil, invalid("body failed validation: body.children.length should be between 1 and %d.", ChildrenMax)
	}
	// validate everything before changing anything
	var pending []*node
	for i, child := range children {
		where := fmt.Sprintf("body.children[%d]", i)
		var kind string
		if json.Unmarshal(child["type"], &kind) != nil || kind == "" {
			return nil, invalid("body failed validation: %s.type should be defined.", where)
		}
		if e := onlyKeys(child, where, "object", "type", kind); e != nil {
			return nil, e
		}
		var payload map[string]json.RawMessage
		if json.Unmarshal(child[kind], &payload) != nil || payload == nil {
			return nil, invalid("body failed validation: %s.%s should be defined.", where, kind)
		}
		switch kind {
		case "paragraph":
			if e := onlyKeys(payload, where+".paragraph", "rich_text", "color"); e != nil {
				return nil, e
			}
			text, e := parseRichText(payload["rich_text"], where+".paragraph.rich_text")
			if e != nil {
				return nil, e
			}
			pending = append(pending, &node{kind: kind, text: text})
		case "file", "image", "video", "audio", "pdf":
			if e := onlyKeys(payload, where+"."+kind, "type", "file_upload", "external", "caption", "name"); e != nil {
				return nil, e
			}
			n := &node{kind: kind}
			if payload["caption"] != nil {
				caption, e := parseRichText(payload["caption"], where+"."+kind+".caption")
				if e != nil {
					return nil, e
				}
				n.caption = caption
			}
			var source string
			_ = json.Unmarshal(payload["type"], &source)
			switch source {
			case "file_upload":
				var ref struct {
					ID string `json:"id"`
				}
				if json.Unmarshal(payload["file_upload"], &ref) != nil || ref.ID == "" {
					return nil, invalid("body failed validation: %s.%s.file_upload.id should be defined.", where, kind)
				}
				u := s.uploads[canonicalID(ref.ID)]
				if u == nil {
					return nil, invalid("Could not find file upload with ID: %s.", ref.ID)
				}
				if status := s.uploadStatus(u); status != "uploaded" {
					return nil, invalid("File upload %s has status `%s`; it must be `uploaded` to be attached.", ref.ID, status)
				}
				if allowed, limited := mediaExtensions[kind]; limited && s.StrictTypes {
					ext := strings.ToLower(path.Ext(u.filename))
					if !strings.Contains(" "+allowed+" ", " "+ext+" ") {
						return nil, invalid("A file with the extension `%s` cannot be used in a %s block.", ext, kind)
					}
				}
				n.hosted, n.uploadID = true, u.id
				n.name = strings.ReplaceAll(u.filename, " ", "_") // seen on the real service
				if payload["name"] != nil {
					var name string
					if json.Unmarshal(payload["name"], &name) != nil {
						return nil, invalid("body failed validation: %s.%s.name should be a string.", where, kind)
					}
					n.name = name
				}
			case "external":
				var ref struct {
					URL string `json:"url"`
				}
				if json.Unmarshal(payload["external"], &ref) != nil || ref.URL == "" {
					return nil, invalid("body failed validation: %s.%s.external.url should be defined.", where, kind)
				}
				n.externalURL, n.name = ref.URL, path.Base(ref.URL)
			default:
				return nil, invalid("body failed validation: %s.%s.type should be `\"file_upload\"` or `\"external\"`.", where, kind)
			}
			pending = append(pending, n)
		default:
			return nil, invalid("%s: this mock does not make %s blocks.", where, kind)
		}
	}
	results := []map[string]any{}
	for _, n := range pending {
		n.parent = parent.id
		s.addNode(n)
		if u := s.uploads[n.uploadID]; u != nil {
			u.attached = true
		}
		results = append(results, s.blockObject(n))
	}
	return map[string]any{"object": "list", "results": results, "next_cursor": nil, "has_more": false, "type": "block", "block": map[string]any{}}, nil
}

// ---------------------------------------------------------------------------
// File uploads
// ---------------------------------------------------------------------------

func (s *Server) uploadStatus(u *upload) string {
	if u.status != "failed" && !u.attached && s.Now().After(u.created.Add(uploadTTL)) {
		return "expired"
	}
	return u.status
}

func (s *Server) uploadObject(u *upload) map[string]any {
	var expiry any
	if !u.attached {
		expiry = u.created.Add(uploadTTL).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	var filename, length any
	if u.hasFilename {
		filename = u.filename
	}
	if u.content != nil {
		length = len(u.content)
	}
	object := map[string]any{
		"object": "file_upload", "id": u.id, "created_time": stamp(u.created), "last_edited_time": stamp(u.created),
		"created_by": map[string]any{"id": "00000000-0000-4000-8000-000000000001", "type": "bot"},
		"in_trash":   false, "archived": false,
		"expiry_time": expiry, "status": s.uploadStatus(u),
		"filename": filename, "content_type": nil, "content_length": length,
	}
	if u.mode == "multi_part" {
		object["number_of_parts"] = map[string]any{"total": u.total, "sent": len(u.parts)}
		object["complete_url"] = s.http.URL + "/v1/file_uploads/" + u.id + "/complete"
	}
	if u.status == "pending" {
		object["upload_url"] = s.http.URL + "/v1/file_uploads/" + u.id + "/send"
	}
	return object
}

func (s *Server) checkFilename(filename string) *apiError {
	if len(filename) > FilenameMax {
		return invalid("body failed validation: body.filename.length should be ≤ `%d` bytes.", FilenameMax)
	}
	if s.StrictTypes {
		if ext := strings.ToLower(path.Ext(filename)); !SupportedExtensions[ext] {
			return invalid("The file extension `%s` is not a supported file type.", ext)
		}
	}
	return nil
}

func (s *Server) createUpload(r *http.Request, body []byte) (any, *apiError) {
	object, e := decodeObject(r, body)
	if e != nil {
		return nil, e
	}
	if e := onlyKeys(object, "body", "mode", "filename", "content_type", "number_of_parts", "external_url"); e != nil {
		return nil, e
	}
	mode := "single_part"
	if object["mode"] != nil {
		if json.Unmarshal(object["mode"], &mode) != nil || (mode != "single_part" && mode != "multi_part") {
			return nil, invalid("body failed validation: body.mode should be `\"single_part\"` or `\"multi_part\"` in this mock.")
		}
	}
	u := &upload{id: newID(), mode: mode, status: "pending", created: s.Now(), parts: map[int][]byte{}}
	if object["filename"] != nil {
		if json.Unmarshal(object["filename"], &u.filename) != nil || u.filename == "" {
			return nil, invalid("body failed validation: body.filename should be a non-empty string.")
		}
		u.hasFilename = true
		if e := s.checkFilename(u.filename); e != nil {
			return nil, e
		}
	}
	if mode == "multi_part" {
		if !u.hasFilename {
			return nil, invalid("body failed validation: body.filename should be defined for multi_part uploads.")
		}
		var parts float64
		if json.Unmarshal(object["number_of_parts"], &parts) != nil || parts != float64(int(parts)) || parts < 1 || parts > MaxParts {
			return nil, invalid("body failed validation: body.number_of_parts should be an integer between 1 and %d.", MaxParts)
		}
		u.total = int(parts)
	} else if object["number_of_parts"] != nil {
		return nil, invalid("body failed validation: body.number_of_parts should be not present for single_part uploads.")
	}
	s.uploads[u.id] = u
	return s.uploadObject(u), nil
}

func (s *Server) getUpload(id string) (any, *apiError) {
	u := s.uploads[canonicalID(id)]
	if u == nil {
		return nil, notFound("file upload", id)
	}
	return s.uploadObject(u), nil
}

func (s *Server) sendUpload(id string, r *http.Request, body []byte) (any, *apiError) {
	u := s.uploads[canonicalID(id)]
	if u == nil {
		return nil, notFound("file upload", id)
	}
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return nil, invalid("Content-Type must be multipart/form-data with a boundary.")
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	var (
		order      []string
		data       []byte
		haveFile   bool
		partName   string
		partNumber string
		haveNumber bool
	)
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, invalid("Malformed multipart body: %v", err)
		}
		content, err := io.ReadAll(part)
		if err != nil {
			return nil, invalid("Malformed multipart body: %v", err)
		}
		order = append(order, part.FormName())
		switch part.FormName() {
		case "file":
			if haveFile || part.FileName() == "" {
				return nil, invalid("Expected exactly one `file` field carrying a file name.")
			}
			haveFile, data, partName = true, content, part.FileName()
		case "part_number":
			if haveNumber {
				return nil, invalid("Expected at most one `part_number` field.")
			}
			haveNumber, partNumber = true, string(content)
		default:
			return nil, invalid("Unexpected form field `%s`: expected `file` and, for multi_part uploads, `part_number`.", part.FormName())
		}
	}
	s.fieldOrder = append(s.fieldOrder, order)
	if !haveFile {
		return nil, invalid("Expected a `file` field.")
	}
	if status := s.uploadStatus(u); status != "pending" {
		return nil, invalid("File upload status is `%s`, expected `pending`.", status)
	}
	if !u.hasFilename {
		if e := s.checkFilename(partName); e != nil {
			return nil, e
		}
	}
	if len(data) == 0 {
		return nil, invalid("The file is empty.")
	}
	u.partNames = append(u.partNames, partName)
	if u.mode == "single_part" {
		if haveNumber {
			return nil, invalid("`part_number` is only for multi_part uploads.")
		}
		if len(data) > SingleMax {
			return nil, invalid("The file is larger than 20 MiB: use a multi_part upload.")
		}
		if int64(len(data)) > s.MaxUpload {
			return nil, invalid("The file exceeds the workspace file size limit of %d bytes.", s.MaxUpload)
		}
		if !u.hasFilename {
			u.filename = partName
		}
		u.content, u.status = data, "uploaded"
		return s.uploadObject(u), nil
	}
	if !haveNumber || !regexp.MustCompile(`^[1-9][0-9]{0,4}$`).MatchString(partNumber) {
		return nil, invalid("`part_number` should be an integer between 1 and the number of parts.")
	}
	number, _ := strconv.Atoi(partNumber)
	if number > u.total {
		return nil, invalid("`part_number` %d exceeds number_of_parts %d.", number, u.total)
	}
	if len(data) > PartMax {
		return nil, invalid("A part is larger than 20 MiB.")
	}
	if number != u.total && len(data) < PartMin {
		return nil, invalid("A part other than the last one is smaller than 5 MiB.")
	}
	if _, sent := u.parts[number]; sent {
		u.resent = true
		if s.RejectPartResend {
			return nil, invalid("Part %d was already sent.", number)
		}
	}
	u.parts[number] = data
	var total int64
	for _, p := range u.parts {
		total += int64(len(p))
	}
	if total > s.MaxUpload {
		return nil, invalid("The file exceeds the workspace file size limit of %d bytes.", s.MaxUpload)
	}
	return s.uploadObject(u), nil
}

func (s *Server) completeUpload(id string, body []byte) (any, *apiError) {
	u := s.uploads[canonicalID(id)]
	if u == nil {
		return nil, notFound("file upload", id)
	}
	if trimmed := strings.TrimSpace(string(body)); trimmed != "" && trimmed != "{}" {
		return nil, invalid("The complete request takes no body parameters.")
	}
	if u.mode != "multi_part" {
		return nil, invalid("Only multi_part uploads are completed.")
	}
	if status := s.uploadStatus(u); status != "pending" {
		return nil, invalid("File upload status is `%s`, expected `pending`.", status)
	}
	var content []byte
	for number := 1; number <= u.total; number++ {
		part, ok := u.parts[number]
		if !ok {
			return nil, invalid("Part %d of %d has not been sent.", number, u.total)
		}
		content = append(content, part...)
	}
	u.content, u.status = content, "uploaded"
	for number := range u.parts {
		u.parts[number] = nil // keep the count, release the bytes
	}
	return s.uploadObject(u), nil
}

// ---------------------------------------------------------------------------
// The file store behind signed URLs
// ---------------------------------------------------------------------------

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		// Like the real store: a signed URL together with an Authorization
		// header is refused.
		s.authOnFile++
		http.Error(w, "Only one auth mechanism allowed", http.StatusBadRequest)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "SignatureDoesNotMatch", http.StatusForbidden)
		return
	}
	sig, ok := s.signatures[r.URL.Query().Get("X-Mock-Signature")]
	segments := strings.Split(strings.TrimPrefix(r.URL.Path, "/files/"), "/")
	if !ok || len(segments) < 1 || segments[0] != sig.blockID || s.Now().After(sig.expires) {
		http.Error(w, "AccessDenied: Request has expired or the signature does not match", http.StatusForbidden)
		return
	}
	n := s.nodes[sig.blockID]
	u := s.uploads[n.uploadID]
	if u == nil {
		http.Error(w, "NoSuchKey", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(u.content))
}
