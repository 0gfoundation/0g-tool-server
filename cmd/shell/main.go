// Command shell is tool-shell, the only program of the tools' CVM that can be
// reached from outside. See README.md.
package main

import (
	"context"
	"io"
	stdlog "log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/shell"
	"github.com/0gfoundation/0g-tool-server/internal/tee"
)

// Fixed: whoever starts the image chooses its environment, and must not be able
// to send the calls elsewhere. Only the two tokens are read from it.
const (
	listenAddr   = ":3080"
	toolServer   = "http://tool-server:8080"
	dstackSocket = "/var/run/dstack.sock"

	attestTimeout = time.Minute
	// shutdownTimeout is above the longest web search, 17 seconds.
	shutdownTimeout = 20 * time.Second
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	// net/http's client reports stray data from tool-server here.
	stdlog.SetOutput(io.Discard)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, readTokens(), dstackSocket, listenAddr, toolServer, log); err != nil {
		log.Error("tool-shell stopped", "error", err.Error())
		os.Exit(1)
	}
}

func readTokens() shell.Tokens {
	return shell.Tokens{
		Staging: strings.TrimSpace(os.Getenv("TOOL_TOKEN_STAGING")),
		Mainnet: strings.TrimSpace(os.Getenv("TOOL_TOKEN_MAINNET")),
	}
}

// run serves until ctx ends, then lets running calls finish. Their signatures
// can no longer be fetched then.
func run(ctx context.Context, tokens shell.Tokens, socket, addr, toolServer string, log *slog.Logger) error {
	if err := tokens.Check(); err != nil {
		return err
	}
	attestCtx, cancel := context.WithTimeout(ctx, attestTimeout)
	defer cancel()
	id, err := tee.New(attestCtx, socket)
	if err != nil {
		return err
	}
	h, err := shell.New(id, tokens, toolServer, log)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := newHTTPServer(h, log)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	log.Info("tool-shell listening", "addr", ln.Addr().String(), "signer", id.Address)

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	log.Info("tool-shell shutting down")
	stopCtx, cancelStop := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancelStop()
	return srv.Shutdown(stopCtx)
}

func newHTTPServer(h http.Handler, log *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		// For requests without a use for a body; a call sets its own limit.
		ReadTimeout: 15 * time.Second,
		// From the end of the headers: 5 seconds for the body, 50 for the tool,
		// and the rest for the answer.
		WriteTimeout: 75 * time.Second,
		IdleTimeout:  90 * time.Second,
		ErrorLog:     slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}
