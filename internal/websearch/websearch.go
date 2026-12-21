// Package websearch is the web-search tool: it redacts the query, sends it to
// the search engine and returns the results.
package websearch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/0gfoundation/0g-tool-server/internal/exa"
	"github.com/0gfoundation/0g-tool-server/internal/redact"
	"github.com/0gfoundation/0g-tool-server/internal/tool"
)

const (
	maxQueryChars = 400
	// maxInput leaves ample room for 400 characters, each at most 12 bytes as
	// JSON escapes.
	maxInput = 16 << 10
)

// Searcher runs a search. Its errors must not contain the query, a URL or
// anything the search engine returned, because they are logged.
type Searcher interface {
	Search(ctx context.Context, query string) ([]exa.Result, error)
}

// Tool is the web-search tool.
type Tool struct{ search Searcher }

// New returns the tool on top of search.
func New(search Searcher) *Tool { return &Tool{search} }

// Name implements tool.Tool.
func (*Tool) Name() string { return "web-search" }

// MaxInput implements tool.Tool.
func (*Tool) MaxInput() int { return maxInput }

// MaxDuration implements tool.Tool.
func (*Tool) MaxDuration() time.Duration { return exa.MaxDuration }

type output struct {
	SentQuery  string             `json:"sent_query"`
	Redactions []redact.Redaction `json:"redactions"`
	Results    []result           `json:"results"`
}

type result struct {
	Title         string `json:"title"`
	URL           string `json:"url"`
	Content       string `json:"content"`
	PublishedDate string `json:"published_date,omitempty"`
}

// Run implements tool.Tool.
func (t *Tool) Run(ctx context.Context, input json.RawMessage) (tool.Result, error) {
	query, ok := parse(input)
	if !ok {
		return tool.Result{}, tool.InvalidInput("")
	}

	clean := redact.Redact(query)
	res := tool.Result{Redactions: clean.Redactions}
	if clean.Query == "" {
		return res, &tool.Error{
			Status:  http.StatusBadRequest,
			Message: "Nothing is left to search for after redaction.",
			Type:    "invalid_request_error",
			Code:    "query_empty_after_redaction",
		}
	}

	found, err := t.search.Search(ctx, clean.Query)
	if err != nil {
		if errors.Is(err, exa.ErrRefused) {
			// Not a 502: the router would count it against this server, and one
			// caller repeating such a query could take the tool away from all.
			return res, tool.InvalidInput(err.Error())
		}
		return res, tool.BackendFailed(err.Error())
	}
	results := make([]result, 0, len(found)) // never nil: encodes as []
	for _, f := range found {
		results = append(results, result(f))
	}
	if len(results) > 0 {
		res.Units = 1
	}
	res.Output = output{SentQuery: clean.Query, Redactions: clean.Redactions, Results: results}
	return res, nil
}

// parse returns the trimmed query.
func parse(raw json.RawMessage) (string, bool) {
	var input struct {
		Query string `json:"query"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &input) != nil {
		return "", false
	}
	query := strings.TrimSpace(input.Query)
	n := utf8.RuneCountInString(query)
	return query, n >= 1 && n <= maxQueryChars
}
