// Package webfetch is the web-fetch tool: it checks a link, has Exa read the
// page and returns the text. The page is fetched from Exa's network, not ours.
package webfetch

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/exa"
	"github.com/0gfoundation/0g-tool-server/internal/tool"
)

const (
	defaultMaxChars = 20_000
	maxMaxChars     = 100_000
	// maxInput leaves ample room for a link of maxLinkChars characters, each at
	// most 12 bytes as JSON escapes.
	maxInput = 32 << 10
)

// Fetcher reads a page. Its errors must not contain the link or anything the
// page or Exa returned, because they are logged.
type Fetcher interface {
	Fetch(ctx context.Context, link string, maxChars int) (exa.Page, error)
}

// Tool is the web-fetch tool.
type Tool struct{ fetcher Fetcher }

// New returns the tool on top of fetcher.
func New(fetcher Fetcher) *Tool { return &Tool{fetcher} }

// Name implements tool.Tool.
func (*Tool) Name() string { return "web-fetch" }

// MaxInput implements tool.Tool.
func (*Tool) MaxInput() int { return maxInput }

// MaxDuration implements tool.Tool.
func (*Tool) MaxDuration() time.Duration { return exa.MaxFetchDuration }

type output struct {
	URL       string `json:"url"`
	Title     string `json:"title"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
	// Not "error": the gateway puts these fields at the top of its answer,
	// where a client may take any "error" for a failed request.
	FetchError string `json:"fetch_error,omitempty"`
}

// Run implements tool.Tool.
func (t *Tool) Run(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var input struct {
		URL      string `json:"url"`
		MaxChars *int   `json:"max_chars"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &input) != nil {
		return tool.Result{}, tool.InvalidInput("")
	}
	maxChars := defaultMaxChars
	if input.MaxChars != nil {
		maxChars = *input.MaxChars
	}
	if maxChars < 1 || maxChars > maxMaxChars || !allowed(input.URL) {
		return tool.Result{}, tool.InvalidInput("")
	}

	page, err := t.fetcher.Fetch(ctx, input.URL, maxChars)
	switch {
	case errors.Is(err, exa.ErrPageUnavailable):
		// Not a 502: the router would count it against this server.
		return tool.Result{Output: output{URL: input.URL, FetchError: "page_unavailable"}}, nil
	case errors.Is(err, exa.ErrRefused):
		return tool.Result{}, tool.InvalidInput(err.Error())
	case err != nil:
		return tool.Result{}, tool.BackendFailed(err.Error())
	}
	return tool.Result{
		Output: output{URL: input.URL, Title: page.Title, Text: page.Text, Truncated: page.Truncated},
		Units:  1,
	}, nil
}
