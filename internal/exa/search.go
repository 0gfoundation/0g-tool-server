package exa

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const (
	searchType     = "auto"
	maxResults     = 5
	highlightChars = 800
	maxBody        = 1 << 20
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

// Search returns at most 5 results in Exa's order. query must already be
// redacted.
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
		content := strings.TrimSpace(strings.Join(r.Highlights, " "))
		if content == "" {
			content = strings.TrimSpace(r.Text)
		}
		results = append(results, Result{Title: r.Title, URL: r.URL, Content: cut(content, highlightChars), PublishedDate: day(r.PublishedDate)})
	}
	return results, nil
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
