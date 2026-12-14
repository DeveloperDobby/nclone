// nclone is upstream rclone with one extra backend, "notion", which stores
// files as attachments on Notion pages.
//
// It is built as a separate module that imports rclone as a library, so no
// upstream file is modified and following a new rclone release only means
// changing the version in go.mod. What this file changes is only the name the
// program shows: usage lines and the version say nclone. The configuration
// file stays rclone's own (rclone.conf), so rclone and nclone share remotes.
//
// "selfupdate" would replace nclone with an official rclone, which has no
// Notion backend: release builds leave it out with -tags noselfupdate, and
// rename takes it out of any other build, such as one made by "go install".
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/coreos/go-semver/semver"
	_ "github.com/rclone/rclone/backend/all" // all upstream backends
	"github.com/rclone/rclone/cmd"
	_ "github.com/rclone/rclone/cmd/all" // all upstream commands
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fshttp"
	"github.com/rclone/rclone/lib/atexit"
	"github.com/rclone/rclone/lib/buildinfo"
	_ "github.com/rclone/rclone/lib/plugin" // upstream plugin loader
	"github.com/spf13/cobra"

	_ "github.com/DeveloperDobby/nclone/backend/notion" // the Notion backend
)

// name is what the program calls itself.
const name = "nclone"

// version of nclone, set when building: -ldflags "-X main.version=vX.Y.Z"
var version = "dev"

// releasesURL answers with the latest release of nclone that is not a
// pre-release. NCLONE_RELEASES_URL replaces it, for the tests.
const releasesURL = "https://api.github.com/repos/DeveloperDobby/nclone/releases/latest"

// currentVersion is the version set when building, else the module version
// that "go install module@version" records, else "dev".
func currentVersion() string {
	if version != "dev" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return version
}

// release is the part of a GitHub release that is used.
type release struct {
	TagName     string    `json:"tag_name"`
	HTMLURL     string    `json:"html_url"`
	PublishedAt time.Time `json:"published_at"`
}

// latestRelease asks GitHub for the latest release.
func latestRelease(ctx context.Context, url string) (*release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := fshttp.NewClient(ctx).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", url, resp.Status)
	}
	var latest release
	if err := json.Unmarshal(body, &latest); err != nil || latest.TagName == "" {
		return nil, fmt.Errorf("%s gave no release tag", url)
	}
	if latest.HTMLURL == "" {
		latest.HTMLURL = "https://github.com/DeveloperDobby/nclone/releases/latest"
	}
	return &latest, nil
}

// parseVersion reads a version such as v1.2.3 or v1.2.3-rc1.
func parseVersion(v string) (*semver.Version, error) {
	return semver.NewVersion(strings.TrimPrefix(v, "v"))
}

// checkVersion prints this version and the latest nclone release, the way
// "rclone version --check" does for rclone, and where to get the release
// when it is newer.
func checkVersion(ctx context.Context, w io.Writer) error {
	url := releasesURL
	if override := os.Getenv("NCLONE_RELEASES_URL"); override != "" {
		url = override
	}
	yours := currentVersion()
	_, _ = fmt.Fprintf(w, "yours:  %s\n", yours)
	latest, err := latestRelease(ctx, url)
	if err != nil {
		return fmt.Errorf("could not look up the latest nclone release: %w", err)
	}
	released := ""
	if !latest.PublishedAt.IsZero() {
		released = " (released " + latest.PublishedAt.Format("2006-01-02") + ")"
	}
	_, _ = fmt.Fprintf(w, "latest: %s%s\n", latest.TagName, released)
	newest, errLatest := parseVersion(latest.TagName)
	current, errYours := parseVersion(yours)
	switch {
	case errLatest != nil:
		return errors.New("the latest release has a tag that is not a version")
	case errYours != nil:
		_, _ = fmt.Fprintf(w, "  this build is not a release, so it cannot be compared; releases: %s\n", latest.HTMLURL)
	case current.LessThan(*newest):
		_, _ = fmt.Fprintf(w, "  upgrade: %s\n", latest.HTMLURL)
	}
	return nil
}

// showVersion prints what "rclone version" prints, under nclone's name and
// with the rclone release it is built on.
func showVersion() {
	osVersion, osKernel := buildinfo.GetOSVersion()
	if osVersion == "" {
		osVersion = "unknown"
	}
	if osKernel == "" {
		osKernel = "unknown"
	}
	linking, tags := buildinfo.GetLinkingAndTags()
	fmt.Printf("%s %s (rclone %s)\n", name, currentVersion(), fs.VersionTag)
	fmt.Printf("- os/version: %s\n", osVersion)
	fmt.Printf("- os/kernel: %s\n", osKernel)
	fmt.Printf("- os/type: %s\n", runtime.GOOS)
	fmt.Printf("- os/arch: %s\n", buildinfo.GetArch())
	fmt.Printf("- go/version: %s\n", runtime.Version())
	fmt.Printf("- go/linking: %s\n", linking)
	fmt.Printf("- go/tags: %s\n", tags)
}

// showLocalFlags replaces the rclone help template function of the same
// name, which tells the root command apart by the name "rclone". Without it
// the root help would list every global flag a second time.
func showLocalFlags(c *cobra.Command) bool {
	return c.CalledAs() != name && c.CalledAs() != ""
}

// rename makes the program call itself nclone. It runs before cmd.Main,
// which sets up the root command, so each hook only wraps what rclone does.
func rename(root *cobra.Command) {
	root.Use = name

	// "nclone --version" and "nclone -V": rclone answers these in the root
	// command's Run, which cmd.Main sets; PreRun runs just before it.
	root.PreRun = func(c *cobra.Command, args []string) {
		if f := c.Flags().Lookup("version"); f != nil && f.Changed {
			showVersion()
			atexit.Run()
			os.Exit(0)
		}
	}

	for _, sub := range root.Commands() {
		switch {
		case sub.Name() == "selfupdate":
			root.RemoveCommand(sub)
		case sub.Name() == "version" && sub.RunE != nil:
			// "nclone version": --check looks at nclone's own releases,
			// --deps is left to rclone.
			runE := sub.RunE
			sub.RunE = func(c *cobra.Command, args []string) error {
				if deps, _ := c.Flags().GetBool("deps"); deps {
					return runE(c, args)
				}
				cmd.CheckArgs(0, 0, c, args)
				if check, _ := c.Flags().GetBool("check"); check {
					// Like "rclone version --check": a failed lookup is
					// reported, not treated as a wrong command line.
					if err := checkVersion(context.Background(), os.Stdout); err != nil {
						fs.Errorf(nil, "%v", err)
					}
					return nil
				}
				showVersion()
				return nil
			}
		}
	}

	// Help and usage are drawn after cmd.Main has registered rclone's
	// template functions, so the replacement goes in at that moment.
	help, usage := root.HelpFunc(), root.UsageFunc()
	root.SetHelpFunc(func(c *cobra.Command, args []string) {
		cobra.AddTemplateFunc("showLocalFlags", showLocalFlags)
		help(c, args)
	})
	root.SetUsageFunc(func(c *cobra.Command) error {
		cobra.AddTemplateFunc("showLocalFlags", showLocalFlags)
		return usage(c)
	})
}

func main() {
	rename(cmd.Root)
	cmd.Main()
}
