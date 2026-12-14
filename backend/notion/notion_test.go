// Runs rclone's standard backend test suite against the mock Notion server.
package notion

import (
	"testing"

	"github.com/rclone/rclone/fstest/fstests"

	"github.com/DeveloperDobby/nclone/internal/notionmock"
)

const testToken = "secret_mockTokenForTests0123456789"

// TestIntegration runs the suite every rclone backend has to pass.
//
// The suite uses file names such as "potato" and "retry-Status500.bin", so the
// mock's file type check is switched off here; it is exercised by the tests
// in notion_internal_test.go.
func TestIntegration(t *testing.T) {
	mock := notionmock.New(testToken)
	defer mock.Close()
	mock.StrictTypes = false
	root := mock.AddPage("rclone test root")

	t.Setenv("RCLONE_CONFIG_TESTNOTION_TYPE", "notion")
	t.Setenv("RCLONE_CONFIG_TESTNOTION_TOKEN", testToken)
	t.Setenv("RCLONE_CONFIG_TESTNOTION_ROOT_PAGE", root)
	t.Setenv("RCLONE_CONFIG_TESTNOTION_API_URL", mock.URL())
	t.Setenv("RCLONE_CONFIG_TESTNOTION_MIN_SLEEP", "1ms")

	oldDelay := attachCheckDelay
	attachCheckDelay = 0
	defer func() { attachCheckDelay = oldDelay }()

	fstests.Run(t, &fstests.Opt{
		RemoteName: "TestNotion:",
		NilObject:  (*Object)(nil),
		ChunkedUpload: fstests.ChunkedUploadConfig{
			MinChunkSize: minChunkSize,
			MaxChunkSize: 2 * minChunkSize,
		},
	})

	if n := mock.TokenSentToFileStore(); n != 0 {
		t.Errorf("the API token was sent with %d download requests", n)
	}
}
