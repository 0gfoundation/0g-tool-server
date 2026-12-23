package exa

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	searchType     = "auto"
	maxResults     = 5
	highlightChars = 800
	maxBody        = 1 << 20
	// maxURLChars is as long as a link web-fetch takes. A result with a longer
	// URL is left out, not cut: a cut URL is another link, which a client would
	// cite or fetch. With maxTitleChars and highlightChars it bounds the size of
	// an answer, since Exa has no limit for a title or a URL.
	maxURLChars = 2048
)

// Result is one search result.
type Result struct {
	Title   string
	URL     string
	Content string
	// PublishedDate is YYYY-MM-DD, or "" when unknown.
	PublishedDate string
}

type request struct {
	Query      string   `json:"query"`
	Type       string   `json:"type"`
	NumResults int      `json:"numResults"`
	Contents   contents `json:"contents"`
}

type contents struct {
	Highlights highlights `json:"highlights"`
}

type highlights struct {
	Query         string `json:"query"`
	MaxCharacters int    `json:"maxCharacters"`
}

type response struct {
	Results []struct {
		URL           string   `json:"url"`
		Title         string   `json:"title"`
		Text          string   `json:"text"`
		Highlights    []string `json:"highlights"`
		PublishedDate string   `json:"publishedDate"`
	} `json:"results"`
}

// Search returns Exa's first 5 results in order, leaving out those with no URL
// or a URL of more than maxURLChars; later results do not take their place.
// A URL is returned without the whitespace, control and format characters
// around it, and one of only such characters counts as no URL. Characters
// inside a URL are not checked, so web-fetch may still refuse it. A result
// with a URL but no title or content is kept. query must already be redacted.
func (c *Client) Search(ctx context.Context, query string) ([]Result, error) {
	payload, err := json.Marshal(request{
		Query:      query,
		Type:       searchType,
		NumResults: maxResults,
		Contents:   contents{Highlights: highlights{Query: query, MaxCharacters: highlightChars}},
	})
	if err != nil {
		return nil, errors.New("exa: cannot encode request")
	}
	body, err := c.post(ctx, call{"/search", c.http, maxBody, payload})
	if err != nil {
		return nil, err
	}
	var out response
	if json.Unmarshal(body, &out) != nil {
		return nil, errors.New("exa: invalid response body") // the JSON error can quote it
	}
	if out.Results == nil {
		// Not an empty search: that has "results": [].
		return nil, errors.New("exa: response without results")
	}

	results := make([]Result, 0, maxResults)
	for _, r := range out.Results[:min(len(out.Results), maxResults)] {
		// With no URL a result can be neither cited nor fetched, and it must
		// not make a search billable. A URL that is too long is left out, not
		// cut: see maxURLChars.
		link := strings.TrimFunc(r.URL, blank)
		if link == "" || utf8.RuneCountInString(link) > maxURLChars {
			continue
		}
		content := strings.TrimSpace(strings.Join(r.Highlights, " "))
		if content == "" {
			content = strings.TrimSpace(r.Text)
		}
		results = append(results, Result{
			Title:         cut(r.Title, maxTitleChars),
			URL:           link,
			Content:       cut(content, highlightChars),
			PublishedDate: day(r.PublishedDate),
		})
	}
	return results, nil
}

// blank reports whether r is whitespace or cannot be seen: a control or
// format character, such as a zero-width space.
func blank(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}

// cut returns at most n characters of s. Exa does not always keep to
// maxCharacters: one highlight of 2,981 has been seen for a limit of 800.
func cut(s string, n int) string {
	for i := range s {
		if n == 0 {
			return strings.TrimSpace(s[:i])
		}
		n--
	}
	return s
}

// day returns the date part of an ISO 8601 timestamp, or "".
func day(s string) string {
	if len(s) < len(time.DateOnly) {
		return ""
	}
	s = s[:len(time.DateOnly)]
	if _, err := time.Parse(time.DateOnly, s); err != nil {
		return ""
	}
	return s
}
