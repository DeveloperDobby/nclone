// notionmock runs the mock Notion server on its own, so that a built rclone
// binary can be tried end to end without a Notion account.
//
// It prints the settings to use and serves two addresses: the mock API, and
// an inspection address whose /tree shows what is on the root page. The
// inspection address also answers /releases/latest the way GitHub does, for
// "nclone version --check" with NCLONE_RELEASES_URL pointing at it.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"

	"github.com/DeveloperDobby/nclone/internal/notionmock"
)

func main() {
	token := flag.String("token", "secret_mockTokenForTests0123456789", "token the mock accepts")
	strict := flag.Bool("strict-types", true, "refuse file types the documentation does not list")
	maxUpload := flag.Int64("max-upload", 5*notionmock.MiB, "workspace file size limit in bytes (5 MiB is a free workspace)")
	inspect := flag.String("inspect", "127.0.0.1:0", "address of the inspection server")
	latest := flag.String("latest-release", "v9.9.9", "tag answered at /releases/latest")
	flag.Parse()

	mock := notionmock.New(*token)
	defer mock.Close()
	mock.StrictTypes = *strict
	mock.MaxUpload = *maxUpload
	root := mock.AddPage("mock root page")

	listener, err := net.Listen("tcp", *inspect)
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/tree", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(mock.Tree(root))
	})
	mux.HandleFunc("/requests", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"requests":                 mock.Requests(),
			"token_sent_to_file_store": mock.TokenSentToFileStore(),
		})
	})
	mux.HandleFunc("/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name":     *latest,
			"html_url":     "https://github.com/DeveloperDobby/nclone/releases/tag/" + *latest,
			"published_at": "2026-12-15T00:00:00Z",
			"prerelease":   false,
		})
	})
	go func() { log.Fatal(http.Serve(listener, mux)) }()

	fmt.Printf("api_url=%s\nroot_page=%s\ntoken=%s\ninspect=http://%s\n", mock.URL(), root, *token, listener.Addr())
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	<-stop
}
