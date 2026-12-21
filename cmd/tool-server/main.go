// Command tool-server runs the TEE tools behind the broker. It has no
// authentication and speaks plain HTTP, so it must only be reachable from
// inside the CVM.
package main

import (
	"context"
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
	"github.com/0gfoundation/0g-tool-server/internal/server"
)

const (
	readTimeout = 10 * time.Second
	// shutdownTimeout lets the slowest search finish. The container needs a stop
	// timeout above it (compose: stop_grace_period: 20s); Docker's default is
	// shorter and would cut such a search off.
	shutdownTimeout = exa.MaxDuration + time.Second
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Getenv, log, nil); err != nil {
		log.Error("tool-server stopped", "error", err.Error())
		os.Exit(1)
	}
}

// run serves until ctx ends, then lets running requests finish. ready, if not
// nil, receives the listening address.
func run(ctx context.Context, getenv func(string) string, log *slog.Logger, ready func(net.Addr)) error {
	// net/http's client reports stray upstream data here, content included.
	stdlog.SetOutput(io.Discard)

	key := strings.TrimSpace(getenv("EXA_API_KEY"))
	if key == "" {
		return errors.New("EXA_API_KEY is not set")
	}
	client, err := exa.New(or(getenv("EXA_BASE_URL"), "https://api.exa.ai"), key)
	if err != nil {
		return fmt.Errorf("EXA_BASE_URL: %w", err)
	}

	ln, err := net.Listen("tcp", or(getenv("LISTEN_ADDR"), ":8080"))
	if err != nil {
		return err
	}
	srv := newHTTPServer(server.New(client, log), log)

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
	stopCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return srv.Shutdown(stopCtx)
}

func newHTTPServer(h http.Handler, log *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       readTimeout,
		// Counted from the end of the request headers.
		WriteTimeout: readTimeout + exa.MaxDuration + 3*time.Second,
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
