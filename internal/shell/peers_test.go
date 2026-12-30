package shell

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/tee"
	"github.com/0gfoundation/0g-tool-server/internal/tee/teetest"
)

// TestServePeers serves the tests in testdata/peers, which run in the
// repositories of the gateway and the router, until test-peers.sh stops it.
func TestServePeers(t *testing.T) {
	addr := os.Getenv("PEERS_ADDR")
	if addr == "" {
		t.Skip("only for ./test-peers.sh")
	}
	id, err := tee.New(context.Background(), teetest.Serve(t, teetest.Good()))
	if err != nil {
		t.Fatal(err)
	}
	toolServer := httptest.NewServer(answer(200, good))
	defer toolServer.Close()
	h, err := New(id, tokens, toolServer.URL, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(5*time.Minute, func() { ln.Close() }) // should nobody stop it
	http.Serve(ln, h)
}
