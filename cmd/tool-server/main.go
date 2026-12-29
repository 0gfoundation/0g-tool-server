// Command tool-server runs the TEE tools behind the broker. It has no
// authentication and speaks plain HTTP, so it must only be reachable from
// inside the CVM.
package main

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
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

	"github.com/0gfoundation/0g-tool-server/internal/exa"
	"github.com/0gfoundation/0g-tool-server/internal/fileparse"
	"github.com/0gfoundation/0g-tool-server/internal/server"
	"github.com/0gfoundation/0g-tool-server/internal/tool"
	"github.com/0gfoundation/0g-tool-server/internal/webfetch"
	"github.com/0gfoundation/0g-tool-server/internal/websearch"
)

// Variables only so that a test can shorten them.
var (
	readTimeout = 10 * time.Second
	// writeMargin and shutdownMargin come on top of the slowest tool.
	writeMargin    = 3 * time.Second
	shutdownMargin = time.Second
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	up, err := newUpstream(os.Getenv)
	if err == nil {
		err = run(ctx, os.Getenv, up, log, nil)
	}
	if err != nil {
		log.Error("tool-server stopped", "error", err.Error())
		os.Exit(1)
	}
}

// upstream is what a build fixes; see newUpstream.
type upstream struct {
	exaURL     string
	roots      *x509.CertPool
	listenAddr string
}

// run serves until ctx ends, then lets running requests finish. ready, if not
// nil, receives the listening address.
func run(ctx context.Context, getenv func(string) string, up upstream, log *slog.Logger, ready func(net.Addr)) error {
	// net/http's client reports stray upstream data here, content included.
	stdlog.SetOutput(io.Discard)

	key := strings.TrimSpace(getenv("EXA_API_KEY"))
	if key == "" {
		return errors.New("EXA_API_KEY is not set")
	}
	client, err := exa.New(up.exaURL, key, up.roots)
	if err != nil {
		return err
	}

	files, err := fileparse.New(or(getenv("FILE_PARSER_SOCKET"), "/run/file-parser/file-parser.sock"))
	if err != nil {
		return fmt.Errorf("FILE_PARSER_SOCKET: %w", err)
	}

	return serve(ctx, up.listenAddr, log, ready, allTools(client, files)...)
}

// allTools lists the tools of the service.
func allTools(client *exa.Client, files *fileparse.Tool) []tool.Tool {
	return []tool.Tool{
		websearch.New(client),
		webfetch.New(client),
		files,
	}
}

// serve offers tools on addr until ctx ends.
func serve(ctx context.Context, addr string, log *slog.Logger, ready func(net.Addr), tools ...tool.Tool) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	slowest := maxDuration(tools)
	srv := newHTTPServer(server.New(log, tools...), slowest, log)

	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	log.Info("tool-server listening", "addr", ln.Addr().String())
	if ready != nil {
		ready(ln.Addr())
	}

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	log.Info("tool-server shutting down")
	stopCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout(slowest))
	defer cancel()
	return srv.Shutdown(stopCtx)
}

// maxDuration is the longest that any of tools can take.
func maxDuration(tools []tool.Tool) time.Duration {
	var d time.Duration
	for _, t := range tools {
		d = max(d, t.MaxDuration())
	}
	return d
}

// shutdownTimeout lets the slowest tool finish. The container needs a stop
// timeout above it (compose: stop_grace_period, see README.md); Docker's
// default is shorter and would cut such a request off.
func shutdownTimeout(slowest time.Duration) time.Duration { return slowest + shutdownMargin }

func newHTTPServer(h http.Handler, slowest time.Duration, log *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       readTimeout,
		// Counted from the end of the request headers.
		WriteTimeout: readTimeout + slowest + writeMargin,
		IdleTimeout:  time.Minute,
		// Handler panics are recovered in the server package, so what is left
		// to log here is connection trouble, without content.
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}

func or(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
