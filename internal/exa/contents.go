package exa

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxFetchDuration is the longest Fetch can take, retries included. Exa
	// crawls a page that it has no fresh copy of, which takes seconds.
	MaxFetchDuration = 20 * time.Second
	// livecrawlTimeoutMs is how long Exa may crawl before it answers with what
	// it has.
	livecrawlTimeoutMs = 10_000
	// maxPageBody has room for 100,000 characters at 12 bytes each as JSON
	// escapes, several times over, since Exa may send more than it was asked.
	maxPageBody = 8 << 20
	// maxTitleChars is ours, for a page and a search result: Exa has no limit
	// for a title.
	maxTitleChars = 1000
)

// ErrPageUnavailable means that Exa works but has no text for the page.
var ErrPageUnavailable = errors.New("exa: page unavailable")

// Page is the text of a web page.
type Page struct {
	Title     string
	Text      string
	Truncated bool // the page has, or may have, more text
}

type contentsRequest struct {
	URLs             []string     `json:"urls"`
	Text             textContents `json:"text"`
	LivecrawlTimeout int          `json:"livecrawlTimeout"`
}

type textContents struct {
	MaxCharacters int `json:"maxCharacters"`
}

type contentsResponse struct {
	Results []struct {
		Title string `json:"title"`
		Text  string `json:"text"`
	} `json:"results"`
}

// Fetch returns at most maxChars characters of the page at link.
func (c *Client) Fetch(ctx context.Context, link string, maxChars int) (Page, error) {
	ctx, cancel := context.WithTimeout(ctx, MaxFetchDuration)
	defer cancel()
	payload, err := json.Marshal(contentsRequest{
		URLs: []string{link},
		// One more than wanted shows whether there is more.
		Text:             textContents{MaxCharacters: maxChars + 1},
		LivecrawlTimeout: livecrawlTimeoutMs,
	})
	if err != nil {
		return Page{}, errors.New("exa: cannot encode request")
	}
	body, err := c.post(ctx, call{"/contents", c.fetch, maxPageBody, payload})
	if err != nil {
		return Page{}, err
	}
	var out contentsResponse
	if json.Unmarshal(body, &out) != nil {
		return Page{}, errors.New("exa: invalid response body") // the JSON error can quote it
	}
	if out.Results == nil {
		return Page{}, errors.New("exa: response without results")
	}
	// A page that could not be read is missing from the results; "statuses"
	// says why, which makes no difference here.
	if len(out.Results) == 0 {
		return Page{}, ErrPageUnavailable
	}
	r := out.Results[0]
	page := Page{Title: cut(r.Title, maxTitleChars), Text: strings.TrimSpace(r.Text)}
	if page.Text == "" {
		return Page{}, ErrPageUnavailable
	}
	if utf16Len(r.Text) > maxChars {
		page.Truncated = true
		page.Text = cut(page.Text, maxChars)
		// Exa can cut an emoji in half, which decodes as this.
		page.Text = strings.TrimSuffix(page.Text, string(utf8.RuneError))
	}
	return page, nil
}

// utf16Len is the length as Exa counts it: an emoji is 2. A text that reached
// Exa's limit can therefore have fewer characters than were asked for.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0xFFFF {
			n++
		}
	}
	return n
}
