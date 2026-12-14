// nclone is upstream rclone with one extra backend, "notion", which stores
// files as attachments on Notion pages.
//
// It is built as a separate module that imports rclone as a library, so no
// upstream file is modified and following a new rclone release only means
// changing the version in go.mod. What this file changes is only the name the
// program shows: usage lines and the version say nclone. The configuration
// file stays rclone's own (rclone.conf), so rclone and nclone share remotes.
//
// Build with -tags noselfupdate: "selfupdate" would replace nclone with an
// official rclone, which has no Notion backend.
package main

import (
	"fmt"
	"os"
	"runtime"

	_ "github.com/rclone/rclone/backend/all" // all upstream backends
	"github.com/rclone/rclone/cmd"
	_ "github.com/rclone/rclone/cmd/all" // all upstream commands
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/lib/atexit"
	"github.com/rclone/rclone/lib/buildinfo"
	_ "github.com/rclone/rclone/lib/plugin" // upstream plugin loader
	"github.com/spf13/cobra"

	_ "nclone/backend/notion" // the Notion backend
)

// name is what the program calls itself.
const name = "nclone"

// version of nclone, set when building: -ldflags "-X main.version=vX.Y.Z"
var version = "dev"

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
	fmt.Printf("%s %s (rclone %s)\n", name, version, fs.VersionTag)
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

	// "nclone version"; --check and --deps are left to rclone.
	for _, sub := range root.Commands() {
		if sub.Name() != "version" || sub.RunE == nil {
			continue
		}
		runE := sub.RunE
		sub.RunE = func(c *cobra.Command, args []string) error {
			if c.Flags().Changed("check") || c.Flags().Changed("deps") {
				return runE(c, args)
			}
			cmd.CheckArgs(0, 0, c, args)
			showVersion()
			return nil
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
