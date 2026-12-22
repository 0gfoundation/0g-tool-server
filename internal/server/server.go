// Package server is the HTTP interface of tool-server: POST /tools/run and
// GET /healthz. The formats are in README.md. It knows no tool by name: it
// picks one by the "tool" of the request.
//
// Nothing a caller or an upstream sent may reach a log line or an error
// message: errors can pass through the router in the clear.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/redact"
	"github.com/0gfoundation/0g-tool-server/internal/tool"
)

const (
	// A body above largeBody, or of unknown size, needs one of largeSlots: it
	// takes several times its size in memory while its tool runs. Waiting ones
	// are not read, and give up after largeWait.
	largeBody  = 1 << 20
	largeSlots = 4
	largeWait  = 5 * time.Second
)

// Server handles the tool requests.
type Server struct {
	tools map[string]tool.Tool
	// maxBody is the largest MaxInput of all tools: the tool is only known once
	// the body has been read. The few bytes around the input count too.
	maxBody   int
	large     chan struct{}
	largeWait time.Duration
	log       *slog.Logger
}

// New returns the handler for both routes, offering tools.
func New(log *slog.Logger, tools ...tool.Tool) http.Handler {
	return newServer(log, tools...).handler()
}

func newServer(log *slog.Logger, tools ...tool.Tool) *Server {
	s := &Server{tools: make(map[string]tool.Tool, len(tools)), large: make(chan struct{}, largeSlots), largeWait: largeWait, log: log}
	for _, t := range tools {
		s.tools[t.Name()] = t
		s.maxBody = max(s.maxBody, t.MaxInput())
	}
	return s
}

func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /tools/run", s.run)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	return mux
}

type runResponse struct {
	Tool   string `json:"tool"`
	Output any    `json:"output"`
	Usage  usage  `json:"usage"`
}

type usage struct {
	Units int `json:"units"`
}

var errUnknownTool = &tool.Error{
	Status:  http.StatusNotFound,
	Message: "Unknown tool.",
	Type:    "invalid_request_error",
	Code:    "unknown_tool",
}

// entry collects what is logged about one request.
type entry struct {
	tool       string // "" until the name is known to be one of ours
	units      int
	redactions []redact.Redaction
}

func (s *Server) run(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	e := &entry{}
	resp, toolErr := s.handle(w, r, e)

	status, code, reason, body := http.StatusOK, "", "", any(resp)
	if toolErr != nil {
		status, code, reason = toolErr.Status, toolErr.Code, toolErr.Reason
		body = map[string]*tool.Error{"error": toolErr}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // the caller is gone; nothing to do

	redactions := make([]any, 0, len(e.redactions))
	for _, r := range e.redactions {
		redactions = append(redactions, slog.Int(string(r.Type), r.Count))
	}
	s.log.Info("tool run",
		"tool", e.tool, "status", status, "code", code, "reason", reason,
		"duration_ms", time.Since(start).Milliseconds(), "units", e.units,
		slog.Group("redactions", redactions...))
}

// handle runs one request. It writes nothing, so a panic can still be answered
// with an error; w is only for http.MaxBytesReader.
func (s *Server) handle(w http.ResponseWriter, r *http.Request, e *entry) (resp *runResponse, toolErr *tool.Error) {
	defer func() {
		if recover() != nil {
			// The panic value can hold request content, the place cannot.
			e.units = 0
			resp, toolErr = nil, tool.BackendFailed("panic at "+panicSite())
		}
	}()

	start, ctx := time.Now(), r.Context()
	if r.ContentLength > int64(s.maxBody) {
		s.discard(r)
		return nil, tool.InvalidInput("")
	}
	large := r.ContentLength < 0 || r.ContentLength > largeBody
	if large {
		timer := time.NewTimer(s.largeWait)
		defer timer.Stop()
		select {
		case s.large <- struct{}{}:
			defer func() { <-s.large }()
		case <-timer.C:
			s.discard(r)
			return nil, tool.Busy("too many large requests")
		}
	}

	waited := time.Since(start)
	t, input, toolErr := s.parse(http.MaxBytesReader(w, r.Body, int64(s.maxBody)), e)
	if toolErr != nil {
		return nil, toolErr
	}
	if large {
		// The wait counts: the callers' timeouts are built on MaxDuration. The
		// time to receive the body does not: it has a limit of its own.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t.MaxDuration()-waited)
		defer cancel()
	}
	res, err := t.Run(ctx, input)
	e.redactions = res.Redactions
	if err != nil {
		if !errors.As(err, &toolErr) {
			toolErr = tool.BackendFailed("unexpected error") // its text can hold content
		}
		return nil, toolErr
	}
	e.units = res.Units
	return &runResponse{Tool: e.tool, Output: res.Output, Usage: usage{Units: res.Units}}, nil
}

// discard reads what is left of a body that is refused unread. Without it the
// connection is reset while the caller still sends, and the answer is lost.
func (s *Server) discard(r *http.Request) {
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 2*int64(s.maxBody)))
}

// parse returns the tool and its input. The tool name is checked before the
// input, whose format depends on it.
//
// The name is in "tool". A request with "model", the field that named the tool
// before, is refused even if it has a "tool" too: the broker refuses it as
// well, so it can only come from a broker of the old version. Keys are matched
// exactly, unlike with a struct, where "Tool" would do.
func (s *Server) parse(body io.Reader, e *entry) (tool.Tool, json.RawMessage, *tool.Error) {
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, nil, tool.InvalidInput("")
	}
	var req map[string]json.RawMessage
	if json.Unmarshal(raw, &req) != nil || req == nil {
		return nil, nil, tool.InvalidInput("")
	}
	if _, ok := req["model"]; ok {
		return nil, nil, tool.InvalidInput("request with model")
	}
	// An empty name is a malformed request too, not an unknown tool: the router
	// pauses a provider that answers unknown_tool.
	var name string
	if json.Unmarshal(req["tool"], &name) != nil || name == "" {
		return nil, nil, tool.InvalidInput("no tool name")
	}
	t, ok := s.tools[name]
	if !ok {
		return nil, nil, errUnknownTool
	}
	e.tool = name
	input := req["input"]
	if len(input) > t.MaxInput() {
		return nil, nil, tool.InvalidInput("")
	}
	return t, input, nil
}

// panicSite returns the function that panicked. Called from a deferred
// function.
func panicSite() string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	for {
		f, more := frames.Next()
		if !strings.HasPrefix(f.Function, "runtime.") || !more {
			return f.Function
		}
	}
}
