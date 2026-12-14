package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// releases serves answers shaped like GitHub's "latest release".
func releases(t *testing.T, status int, body string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "application/vnd.github+json", r.Header.Get("Accept"))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	t.Setenv("NCLONE_RELEASES_URL", server.URL+"/repos/x/y/releases/latest")
}

func checkWith(t *testing.T, yours string) (string, error) {
	t.Helper()
	old := version
	version = yours
	t.Cleanup(func() { version = old })
	var out bytes.Buffer
	err := checkVersion(context.Background(), &out)
	return out.String(), err
}

const latestJSON = `{"tag_name":"v0.2.0","html_url":"https://github.com/DeveloperDobby/nclone/releases/tag/v0.2.0","published_at":"2026-12-15T01:02:03Z","prerelease":false}`

func TestVersionCheck(t *testing.T) {
	releases(t, http.StatusOK, latestJSON)
	for yours, upgrade := range map[string]bool{
		"v0.1.3":     true,
		"v0.2.0-rc1": true, // the release came after its candidate
		"v0.2.0":     false,
		"v0.3.0-rc1": false,
		"v1.0.0":     false,
	} {
		out, err := checkWith(t, yours)
		require.NoError(t, err, yours)
		assert.Contains(t, out, "yours:  "+yours+"\n", yours)
		assert.Contains(t, out, "latest: v0.2.0 (released 2026-12-15)\n", yours)
		assert.Equal(t, upgrade, bytes.Contains([]byte(out), []byte("  upgrade: https://github.com/DeveloperDobby/nclone/releases/tag/v0.2.0\n")), "%s: %s", yours, out)
	}
	out, err := checkWith(t, "dev")
	require.NoError(t, err)
	assert.Contains(t, out, "cannot be compared")
	assert.NotContains(t, out, "upgrade:")
}

func TestVersionCheckFailures(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
	}{
		{http.StatusNotFound, `{"message":"Not Found"}`},
		{http.StatusForbidden, `{"message":"API rate limit exceeded"}`},
		{http.StatusOK, `not json`},
		{http.StatusOK, `{"tag_name":""}`},
	} {
		releases(t, c.status, c.body)
		out, err := checkWith(t, "v0.2.0")
		require.Error(t, err, "%d %s", c.status, c.body)
		assert.Contains(t, err.Error(), "could not look up the latest nclone release")
		assert.Equal(t, "yours:  v0.2.0\n", out)
	}
	releases(t, http.StatusOK, `{"tag_name":"latest-build"}`)
	_, err := checkWith(t, "v0.2.0")
	require.Error(t, err)
}

func TestRenameTakesOutSelfupdate(t *testing.T) {
	root := &cobra.Command{Use: "rclone"}
	root.AddCommand(&cobra.Command{Use: "selfupdate", Run: func(*cobra.Command, []string) {}})
	root.AddCommand(&cobra.Command{Use: "copy", Run: func(*cobra.Command, []string) {}})
	rename(root)
	assert.Equal(t, "nclone", root.Use)
	var names []string
	for _, sub := range root.Commands() {
		names = append(names, sub.Name())
	}
	assert.Equal(t, []string{"copy"}, names)
}

func TestCurrentVersion(t *testing.T) {
	old := version
	t.Cleanup(func() { version = old })
	version = "v1.2.3"
	assert.Equal(t, "v1.2.3", currentVersion())
	version = "dev"
	assert.Equal(t, "dev", currentVersion(), "a test binary records no module version")
}
