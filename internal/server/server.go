// Package server is the HTTP interface of tool-server: POST /tools/run and
// GET /healthz. The formats are in README.md.
//
// Nothing a caller or the search engine sent may reach a log line or an error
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
	"unicode/utf8"

	"github.com/0gfoundation/0g-tool-server/internal/exa"
	"github.com/0gfoundation/0g-tool-server/internal/redact"
)

const (
	webSearch = "web-search"

	maxQueryChars = 400
	// maxRequestBody leaves ample room for 400 characters, each at most 12
	// bytes as JSON escapes.
	maxRequestBody = 16 << 10
)

// Searcher runs a search. Its errors must not contain the query, a URL or
// anything the search engine returned, because they are logged.
type Searcher interface {
	Search(ctx context.Context, query string) ([]exa.Result, error)
}

// Server handles the tool requests.
type Server struct {
	search Searcher
	log    *slog.Logger
}

// New returns the handler for both routes.
func New(search Searcher, log *slog.Logger) http.Handler {
	s := &Server{search, log}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /tools/run", s.run)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	return mux
}

type runResponse struct {
	Model  string       `json:"model"`
	Output searchOutput `json:"output"`
	Usage  usage        `json:"usage"`
}

type searchOutput struct {
	SentQuery  string             `json:"sent_query"`
	Redactions []redact.Redaction `json:"redactions"`
	Results    []searchResult     `json:"results"`
}

type searchResult struct {
	Title         string `json:"title"`
	URL           string `json:"url"`
	Content       string `json:"content"`
	PublishedDate string `json:"published_date,omitempty"`
}

type usage struct {
	Units int `json:"units"`
}

// apiError is a failure as the caller sees it. All of them are fixed text.
type apiError struct {
	status  int
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code"`
}

var (
	errInvalidInput = &apiError{http.StatusBadRequest, "The tool input is invalid.", "invalid_request_error", "invalid_tool_input"}
	errEmptyQuery   = &apiError{http.StatusBadRequest, "Nothing is left to search for after redaction.", "invalid_request_error", "query_empty_after_redaction"}
	errUnknownTool  = &apiError{http.StatusNotFound, "Unknown tool.", "invalid_request_error", "unknown_tool"}
	errBackend      = &apiError{http.StatusBadGateway, "The tool backend failed.", "api_error", "tool_backend_failed"}
)

// entry collects what is logged about one request.
type entry struct {
	tool       string // "" until the name is known to be one of ours
	units      int
	redactions []redact.Redaction
	reason     string // cause of a 502, or of a query refused by Exa
}

func (s *Server) run(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	e := &entry{}
	resp, apiErr := s.handle(w, r, e)

	status, code, body := http.StatusOK, "", any(resp)
	if apiErr != nil {
		status, code = apiErr.status, apiErr.Code
		body = map[string]*apiError{"error": apiErr}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // the caller is gone; nothing to do

	redactions := make([]any, 0, len(e.redactions))
	for _, r := range e.redactions {
		redactions = append(redactions, slog.Int(string(r.Type), r.Count))
	}
	s.log.Info("tool run",
		"tool", e.tool, "status", status, "code", code, "reason", e.reason,
		"duration_ms", time.Since(start).Milliseconds(), "units", e.units,
		slog.Group("redactions", redactions...))
}

// handle runs one request. It writes nothing, so a panic can still be answered
// with an error; w is only for http.MaxBytesReader.
func (s *Server) handle(w http.ResponseWriter, r *http.Request, e *entry) (resp *runResponse, apiErr *apiError) {
	defer func() {
		if recover() != nil {
			// The panic value can hold request content, the place cannot.
			e.reason, e.units = "panic at "+panicSite(), 0
			resp, apiErr = nil, errBackend
		}
	}()

	query, apiErr := parse(http.MaxBytesReader(w, r.Body, maxRequestBody), e)
	if apiErr != nil {
		return nil, apiErr
	}

	clean := redact.Redact(query)
	e.redactions = clean.Redactions
	if clean.Query == "" {
		return nil, errEmptyQuery
	}

	found, err := s.search.Search(r.Context(), clean.Query)
	if err != nil {
		e.reason = err.Error()
		if errors.Is(err, exa.ErrRefused) {
			// Not a 502: the router would count it against this server, and one
			// caller repeating such a query could take the tool away from all.
			return nil, errInvalidInput
		}
		return nil, errBackend
	}
	results := make([]searchResult, 0, len(found)) // never nil: encodes as []
	for _, f := range found {
		results = append(results, searchResult(f))
	}
	if len(results) > 0 {
		e.units = 1
	}
	return &runResponse{
		Model:  webSearch,
		Output: searchOutput{SentQuery: clean.Query, Redactions: clean.Redactions, Results: results},
		Usage:  usage{Units: e.units},
	}, nil
}

// parse returns the trimmed query. The tool name is checked before the input,
// whose format depends on it.
func parse(body io.Reader, e *entry) (string, *apiError) {
	raw, err := io.ReadAll(body)
	if err != nil {
		return "", errInvalidInput
	}
	var req struct {
		Model string          `json:"model"`
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(raw, &req) != nil {
		return "", errInvalidInput
	}
	if req.Model != webSearch {
		return "", errUnknownTool
	}
	e.tool = webSearch

	var input struct {
		Query string `json:"query"`
	}
	if len(req.Input) == 0 || json.Unmarshal(req.Input, &input) != nil {
		return "", errInvalidInput
	}
	query := strings.TrimSpace(input.Query)
	if n := utf8.RuneCountInString(query); n < 1 || n > maxQueryChars {
		return "", errInvalidInput
	}
	return query, nil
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
