package notion

import (
	"context"
	"fmt"
	"net/http"
	"os"

	"github.com/rclone/rclone/fs"
)

var commandHelp = []fs.CommandHelp{{
	Name:  "status",
	Short: "Show whether the token and root_page work, and the largest file the workspace accepts.",
	Long: `Asks Notion who the token belongs to, whether the page set as root_page can
be reached, and how large a file the workspace accepts. Nothing is changed in
Notion. The token itself is never shown.

    nclone backend status notion:

"ok" is true and "problems" is empty when everything works. A missing insert
or update capability of the connection cannot be seen without writing, so it
shows up only when a file is uploaded.`,
}}

// statusReport is what "backend status" prints, as JSON.
type statusReport struct {
	OK                bool              `json:"ok"`
	Problems          []string          `json:"problems"`
	APIURL            string            `json:"api_url"`
	NotionVersion     string            `json:"notion_version"`
	Token             tokenStatus       `json:"token"`
	Connection        *connectionStatus `json:"connection,omitempty"`
	MaxFileUploadSize string            `json:"max_file_upload_size,omitempty"`
	RootPage          rootPageStatus    `json:"root_page"`
}

type tokenStatus struct {
	Source      string `json:"source"` // token_file or token
	File        string `json:"file,omitempty"`
	FileChanged string `json:"file_changed,omitempty"`
	Accepted    bool   `json:"accepted"`
}

type connectionStatus struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	Owner     string `json:"owner,omitempty"`
	Workspace string `json:"workspace,omitempty"`
}

type rootPageStatus struct {
	ID        string `json:"id"`
	Reachable bool   `json:"reachable"`
	Title     string `json:"title,omitempty"`
	URL       string `json:"url,omitempty"`
	InTrash   bool   `json:"in_trash,omitempty"`
}

// Command runs a backend specific command: see commandHelp.
func (f *Fs) Command(ctx context.Context, name string, arg []string, opt map[string]string) (any, error) {
	switch name {
	case "status":
		return f.status(ctx)
	}
	return nil, fs.ErrorCommandNotFound
}

const timeShown = "2006-01-02 15:04"

// status checks what can be checked without changing anything. Problems are
// reported in the result, not as an error, so that all of them are shown.
func (f *Fs) status(ctx context.Context) (*statusReport, error) {
	report := &statusReport{
		Problems:      []string{},
		APIURL:        f.opt.APIURL,
		NotionVersion: f.opt.NotionVersion,
		Token:         tokenStatus{Source: "token"},
		RootPage:      rootPageStatus{ID: f.rootPageID},
	}
	if f.tokenFile != "" {
		report.Token.Source = "token_file"
		report.Token.File = f.tokenFile
		if looksLikeToken(f.tokenFile) {
			report.Token.File = shown(f.tokenFile) // a placeholder, never the value
		}
		if info, err := os.Stat(f.tokenFile); err == nil {
			report.Token.FileChanged = info.ModTime().Format(timeShown)
		}
	}

	me, err := f.getMe(ctx)
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case isStatus(err, http.StatusUnauthorized):
		report.Problems = append(report.Problems, "Notion rejected the token (401)"+f.tokenHint()+
			": issue a new token, or set token_file to the file that holds the current one")
		return report, nil // nothing else can be checked with this token
	case err != nil:
		report.Problems = append(report.Problems, fmt.Sprintf("could not ask Notion who the token belongs to: %v", err))
	default:
		report.Token.Accepted = true
		report.Connection = &connectionStatus{Name: me.Name, Type: me.Type, Owner: me.Bot.Owner.Type, Workspace: me.Bot.WorkspaceName}
		if limit := me.Bot.WorkspaceLimits.MaxFileUploadSize; limit > 0 {
			report.MaxFileUploadSize = fmt.Sprintf("%s (%d bytes)", fs.SizeSuffix(limit).ByteUnit(), limit)
		} else {
			report.MaxFileUploadSize = "not reported: Notion refuses a file that is too large when it is uploaded"
		}
	}

	root, err := f.getPage(ctx, f.rootPageID)
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case isStatus(err, http.StatusNotFound):
		report.Problems = append(report.Problems, "root_page cannot be reached: open the page in Notion, page menu (...), Connections, and add the connection the token belongs to")
	case isStatus(err, http.StatusForbidden):
		report.Problems = append(report.Problems, "root_page cannot be read: the connection needs the read, update and insert content capabilities")
	case err != nil:
		report.Problems = append(report.Problems, fmt.Sprintf("could not read root_page: %v", err))
	default:
		report.RootPage.Reachable = true
		report.RootPage.Title, report.RootPage.URL = root.title(), root.URL
		if root.InTrash || root.Archived {
			report.RootPage.InTrash = true
			report.Problems = append(report.Problems, "root_page is in the trash: restore it in Notion, or set root_page to another page")
		}
	}
	report.OK = len(report.Problems) == 0
	return report, nil
}

// tokenHint says where the token came from, for a message about a token that
// Notion refused. It never contains the token.
func (f *Fs) tokenHint() string {
	if f.tokenFile == "" {
		return " (the token is the one typed in as option token)"
	}
	hint := " (the token was read from token_file " + shown(f.tokenFile)
	if info, err := os.Stat(f.tokenFile); err == nil {
		hint += ", last changed " + info.ModTime().Format(timeShown)
	}
	hint += ")"
	if info, err := os.Stat(f.tokenFile + ".txt"); err == nil && info.Mode().IsRegular() {
		hint += "; a file named " + shown(f.tokenFile+".txt") + ", last changed " + info.ModTime().Format(timeShown) +
			", is there too: Windows may have hidden its extension, and it may hold a newer token"
	}
	return hint
}
