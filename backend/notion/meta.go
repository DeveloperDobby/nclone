package notion

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	hex32Re = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	peekRe  = regexp.MustCompile(`[?&]p=([0-9a-fA-F-]{32,36})(?:&|$)`)
	extRe   = regexp.MustCompile(`^\.[A-Za-z0-9]{1,16}$`)
	// " · 123 bytes · 2026-12-10T12:05:05Z" at the very end of a caption,
	// optionally followed by " · md5 " and 32 lower case hex digits
	metaRe = regexp.MustCompile(` · (\d+) bytes · (\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z)(?: · md5 ([0-9a-f]{32}))?$`)
)

const captionTimeFormat = "2006-01-02T15:04:05Z"

// hasTokenPrefix reports whether value starts like a Notion token.
func hasTokenPrefix(value string) bool {
	value = strings.TrimSpace(value)
	return strings.HasPrefix(value, "ntn_") || strings.HasPrefix(value, "secret_")
}

// looksLikeToken reports whether a value given for an option other than token
// could be a Notion token put in the wrong place: one with a token prefix, or
// a long run of letters, digits and underscores with nothing that a path or a
// URL would have. Such a value is never shown in a message.
func looksLikeToken(value string) bool {
	value = strings.TrimSpace(value)
	if hasTokenPrefix(value) {
		return true
	}
	if len(value) < 30 {
		return false
	}
	for _, r := range value {
		if r != '_' && r != '-' && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return false
		}
	}
	return true
}

// shown returns an option value quoted for a message, or a placeholder when
// the value could be a token.
func shown(value string) string {
	if looksLikeToken(value) {
		return "(not shown, as it could be a token)"
	}
	for _, r := range value {
		if r < ' ' || r == 0x7f {
			return strconv.Quote(value)
		}
	}
	return `"` + value + `"` // as typed: Windows paths keep single backslashes
}

// parsePageID extracts a Notion page ID from a bare ID or from a page URL and
// returns it as a lower case UUID with dashes.
//
// A URL of a page opened from a database view (...?p=<page id>) yields the
// page, not the view.
func parsePageID(value string) (string, error) {
	text := unquote(strings.TrimSpace(value))
	if text == "" {
		return "", errors.New("root_page is empty: set it to the URL or ID of a Notion page")
	}
	if hasTokenPrefix(text) {
		return "", errors.New("root_page is set to what looks like a Notion token (not shown): set root_page to the page link and keep the token in token_file")
	}
	if strings.Contains(text, "://") {
		withoutFragment, _, _ := strings.Cut(text, "#")
		if m := peekRe.FindStringSubmatch(withoutFragment); m != nil {
			text = m[1]
		} else {
			withoutQuery, _, _ := strings.Cut(withoutFragment, "?")
			withoutQuery = strings.TrimRight(withoutQuery, "/")
			text = withoutQuery[strings.LastIndex(withoutQuery, "/")+1:]
		}
	}
	compact := strings.ReplaceAll(text, "-", "")
	if len(compact) < 32 {
		return "", fmt.Errorf("no Notion ID found in root_page %s: use the full page URL or the 32 character ID", shown(value))
	}
	tail := compact[len(compact)-32:]
	if !hex32Re.MatchString(tail) {
		return "", fmt.Errorf("no Notion ID found in root_page %s: use the full page URL or the 32 character ID", shown(value))
	}
	tail = strings.ToLower(tail)
	return tail[0:8] + "-" + tail[8:12] + "-" + tail[12:16] + "-" + tail[16:20] + "-" + tail[20:32], nil
}

// partFileName is the ASCII file name put in the multipart header. The real
// name travels as JSON when the upload is created, so no header encoding
// rules are involved.
func partFileName(name string) string {
	ext := path.Ext(name)
	if extRe.MatchString(ext) {
		return "upload" + strings.ToLower(ext)
	}
	return "upload.bin"
}

// truncateBytes cuts s to at most limit bytes without splitting a rune, and
// keeps the file extension when it can.
func truncateBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	ext := path.Ext(s)
	if len(ext) > 32 || len(ext) >= limit {
		ext = ""
	}
	stem := s[:len(s)-len(ext)]
	room := limit - len(ext)
	for len(stem) > room {
		_, size := lastRune(stem)
		stem = stem[:len(stem)-size]
	}
	return stem + ext
}

// truncateUnits cuts s to at most limit UTF-16 code units, the way Notion
// counts the length of text, and keeps the file extension when it can.
func truncateUnits(s string, limit int) string {
	if utf16Len(s) <= limit {
		return s
	}
	ext := path.Ext(s)
	if utf16Len(ext) > 32 || utf16Len(ext) >= limit {
		ext = ""
	}
	stem := []rune(s[:len(s)-len(ext)])
	room := limit - utf16Len(ext)
	for utf16Len(string(stem)) > room {
		stem = stem[:len(stem)-1]
	}
	return string(stem) + ext
}

func lastRune(s string) (rune, int) {
	for size := 1; size <= 4 && size <= len(s); size++ {
		b := s[len(s)-size]
		if b&0xC0 != 0x80 { // not a continuation byte: this is where the rune starts
			return rune(b), size
		}
	}
	return 0, 1
}

// formatCaption builds the caption written under an attachment:
//
//	<name> · <size> bytes · <modification time, UTC, to the second> · md5 <checksum>
//
// Notion changes the visible file name (for instance spaces become
// underscores) and its API returns no size, modification time or checksum,
// so the caption is what keeps them. The checksum part is left out when
// md5sum is empty; captions written before v0.2.0 have none.
func formatCaption(name string, size int64, modTime time.Time, md5sum string) string {
	caption := name + " · " + strconv.FormatInt(size, 10) + " bytes · " + captionTime(modTime).Format(captionTimeFormat)
	if md5sum != "" {
		caption += " · md5 " + md5sum
	}
	return caption
}

// captionTime is the time a caption keeps: UTC, to the second, with the year
// kept to four digits so that the caption can be read back.
func captionTime(modTime time.Time) time.Time {
	t := modTime.UTC().Truncate(time.Second)
	if t.Year() < 1 {
		t = time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
	} else if t.Year() > 9999 {
		t = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	}
	return t
}

// captionInfo is what parseCaption recovers from a caption.
type captionInfo struct {
	name    string
	size    int64 // -1 if unknown
	modTime time.Time
	md5     string // "" if the caption has none
	hasMeta bool
}

// parseCaption reads back a caption written by formatCaption. hasMeta is false
// for any other caption, which then says nothing about the file.
func parseCaption(caption string) captionInfo {
	info := captionInfo{name: caption, size: -1}
	loc := metaRe.FindStringSubmatchIndex(caption)
	if loc == nil {
		return info
	}
	size, err := strconv.ParseInt(caption[loc[2]:loc[3]], 10, 64)
	if err != nil {
		return info
	}
	modTime, err := time.Parse(captionTimeFormat, caption[loc[4]:loc[5]])
	if err != nil {
		return info
	}
	info = captionInfo{name: caption[:loc[0]], size: size, modTime: modTime, hasMeta: true}
	if loc[6] >= 0 {
		info.md5 = caption[loc[6]:loc[7]]
	}
	return info
}

// nameFromURL returns the last path element of a download URL, unescaped.
func nameFromURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	base := path.Base(u.Path)
	if base == "." || base == "/" {
		return ""
	}
	return base
}

// parseTime parses a Notion timestamp, returning the zero time on failure.
func parseTime(value string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return t
}
