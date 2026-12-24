// Command file-parser turns PDF files into text for tool-server. It runs in a
// container of its own without a network, because the files are untrusted, and
// listens on a Unix socket. The formats are in README.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/pdftext"
)

const (
	maxFile = 7 << 20
	slots   = 4
	maxWait = 5 * time.Second
	limit   = 30 * time.Second
	// margin is for sending the answer.
	margin = 3 * time.Second
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	socket := os.Getenv("FILE_PARSER_SOCKET")
	if socket == "" {
		socket = "/run/file-parser/file-parser.sock"
	}
	if err := run(ctx, socket, log); err != nil {
		log.Error("file-parser stopped", "error", err.Error())
		os.Exit(1)
	}
}

// run serves until ctx ends, then lets running requests finish.
func run(ctx context.Context, socket string, log *slog.Logger) error {
	parser, err := pdftext.New(slots, limit)
	if err != nil {
		return err
	}
	ln, err := listen(socket)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           newHandler(parser, log),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      maxWait + limit + margin,
		IdleTimeout:       time.Minute,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	log.Info("file-parser listening", "addr", ln.Addr().String())

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	log.Info("file-parser shutting down")
	stopCtx, cancel := context.WithTimeout(context.Background(), maxWait+limit+margin)
	defer cancel()
	return srv.Shutdown(stopCtx)
}

// listen opens the socket. It replaces one that is left from a run that was
// killed, but no other kind of file.
func listen(socket string) (net.Listener, error) {
	if info, err := os.Lstat(socket); err == nil && info.Mode().Type() == os.ModeSocket {
		if err := os.Remove(socket); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	// tool-server runs as the same user.
	if err := os.Chmod(socket, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func newHandler(parser *pdftext.Parser, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("POST /parse", func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		res, scans, status, reason := parse(parser, w, r)
		answer := map[string]any{"text": res.Text, "pages": res.Pages, "cut": res.Cut}
		if scanLimit(r) >= 0 {
			answer["checked"] = scans.Checked
			answer["scans"] = scans.List
		}
		var body any = answer
		if reason != "" {
			body = map[string]string{"error": reason}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body) // the caller is gone; nothing to do
		log.Info("parse", "status", status, "reason", reason, "pages", res.Pages, "scans", len(scans.List),
			"duration_ms", time.Since(start).Milliseconds())
	})
	return mux
}

// parse returns the text of the request's file, or a status and a reason. The
// reason is fixed text; other errors are not passed on, because they can name a
// temporary file.
func parse(parser *pdftext.Parser, w http.ResponseWriter, r *http.Request) (pdftext.Result, pdftext.Scans, int, string) {
	if r.ContentLength > maxFile {
		discard(w, r)
		return pdftext.Result{}, pdftext.Scans{}, http.StatusRequestEntityTooLarge, "too_large"
	}
	res, scans, err := parser.ParseScans(r.Context(), waitFor(r), scanLimit(r), func(deadline time.Time) io.Reader {
		_ = http.NewResponseController(w).SetReadDeadline(deadline) // only a test's writer cannot
		return http.MaxBytesReader(w, r.Body, maxFile)
	})
	var tooLarge *http.MaxBytesError
	switch {
	case err == nil:
		return res, scans, http.StatusOK, ""
	case errors.Is(err, pdftext.ErrUnreadable), errors.Is(err, pdftext.ErrCrashed),
		errors.Is(err, pdftext.ErrNoText), errors.Is(err, pdftext.ErrTimeout):
		return res, scans, http.StatusUnprocessableEntity, err.Error()
	case errors.Is(err, pdftext.ErrBusy):
		discard(w, r)
		return res, scans, http.StatusServiceUnavailable, "busy"
	case r.Context().Err() != nil:
		return res, scans, http.StatusInternalServerError, "caller_left" // only for the log
	case errors.As(err, &tooLarge):
		return res, scans, http.StatusRequestEntityTooLarge, "too_large"
	}
	return res, scans, http.StatusInternalServerError, "internal"
}

// scanLimit is how many pages without text the caller wants as pictures. It is
// below 0 if the caller does not want to know about such pages at all.
func scanLimit(r *http.Request) int {
	n, err := strconv.Atoi(r.Header.Get("Max-Scans"))
	if err != nil || n < 0 {
		return -1
	}
	return min(n, pdftext.MaxScans)
}

// waitFor is how long the request may wait for its turn. tool-server asks for
// less if the request has already waited there.
func waitFor(r *http.Request) time.Duration {
	ms, err := strconv.Atoi(r.Header.Get("Max-Wait-Ms"))
	if err != nil || ms < 0 || ms > int(maxWait/time.Millisecond) {
		return maxWait
	}
	return time.Duration(ms) * time.Millisecond
}

// discard reads what is left of a file that is refused unread. Without it the
// connection is reset while tool-server still sends, and the answer is lost.
func discard(w http.ResponseWriter, r *http.Request) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(margin / 2))
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 2*maxFile))
}
