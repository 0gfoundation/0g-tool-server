// Package exa calls the Exa search API.
//
// It follows 0g-router's backend/pkg/search/exa.go. Errors never carry the
// request, the response or the URL: callers log them.
package exa

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	searchType     = "auto"
	maxResults     = 5
	highlightChars = 800
	maxBody        = 1 << 20
	// maxErrorBody leaves room for an error that repeats the query.
	maxErrorBody = 64 << 10

	// requestTimeout bounds one attempt, as in the router.
	requestTimeout = 5 * time.Second
	// maxRetries and retryBudget bound what a 429 can cost: the number of
	// further attempts, and the total wait between them.
	maxRetries  = 2
	retryBudget = 2 * time.Second
	// retryBackoff is the first wait when there is no Retry-After; it doubles.
	retryBackoff = 250 * time.Millisecond
)

// MaxDuration is the longest Search can take.
const MaxDuration = (1+maxRetries)*requestTimeout + retryBudget

// ErrRefused is wrapped by the error for a search that Exa refuses, normally
// because of what is in it. Trying again is no use. See refused for the doubt.
var ErrRefused = errors.New("exa: search refused")

// Result is one search result.
type Result struct {
	Title   string
	URL     string
	Content string
	// PublishedDate is YYYY-MM-DD, or "" when unknown.
	PublishedDate string
}

// Client calls Exa. It is safe for concurrent use.
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client
	sleep   func(context.Context, time.Duration) error
}

// New returns a client for baseURL.
func New(baseURL, apiKey string) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("exa: base URL must be an http or https URL")
	}
	if apiKey == "" {
		return nil, errors.New("exa: API key is empty")
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		http: &http.Client{
			Timeout: requestTimeout,
			// A redirect would send the query and the key to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		sleep: sleep,
	}, nil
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
	body, err := c.post(ctx, payload)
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

// post sends one search, retrying when Exa answers 429. Exa limits the whole
// team per second, so a short wait is usually enough.
func (c *Client) post(ctx context.Context, payload []byte) ([]byte, error) {
	budget := retryBudget
	for attempt := 0; ; attempt++ {
		body, status, retryAfter, err := c.once(ctx, payload)
		if err != nil {
			return nil, err
		}
		if status == http.StatusOK {
			return body, nil
		}
		statusErr := fmt.Errorf("exa: status %d", status)
		if refused(status, body) {
			return nil, fmt.Errorf("%w: status %d", ErrRefused, status)
		}
		if status != http.StatusTooManyRequests || attempt == maxRetries {
			return nil, statusErr
		}
		wait, ok := retryWait(retryAfter, attempt, time.Now())
		if !ok || wait > budget {
			return nil, statusErr
		}
		budget -= wait
		if c.sleep(ctx, wait) != nil {
			return nil, statusErr
		}
	}
}

// refused reports whether an error reply counts as the search's fault and not
// as a failure of Exa or our account. Exa answers 403 for prohibited content,
// but also when the key lacks access, so there the tag in the body decides. A
// 400 or 422 can also mean that Exa no longer accepts our request format; every
// search then fails this way, which only an alert on the logged reason shows.
func refused(status int, body []byte) bool {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return true
	case http.StatusForbidden:
		var reply struct {
			Tag string `json:"tag"`
		}
		return json.Unmarshal(body, &reply) == nil && reply.Tag == "PROHIBITED_CONTENT"
	}
	return false
}

// once makes one attempt. For a status other than 200, body is only the start
// of the reply and must not reach an error or a log.
func (c *Client) once(ctx context.Context, payload []byte) (body []byte, status int, retryAfter string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/search", bytes.NewReader(payload))
	if err != nil {
		return nil, 0, "", errors.New("exa: cannot create request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-api-key", c.apiKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, "", transportError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Reading it also lets the connection be reused for the retry. The
		// status is known, so a reply that breaks off does not matter.
		body, _ = io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return body, resp.StatusCode, resp.Header.Get("Retry-After"), nil
	}
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, 0, "", transportError(err)
	}
	if len(body) > maxBody {
		return nil, 0, "", errors.New("exa: response too large")
	}
	return body, http.StatusOK, "", nil
}

// transportError keeps only the kind of failure. *url.Error has the URL in it,
// and an HTTP parse error quotes what the server sent.
func transportError(err error) error {
	var timeout interface{ Timeout() bool }
	var op *net.OpError
	switch {
	case errors.Is(err, context.Canceled):
		return errors.New("exa: canceled")
	case errors.As(err, &timeout) && timeout.Timeout():
		return errors.New("exa: timeout")
	case errors.As(err, &op) && op.Op == "dial":
		return errors.New("exa: cannot connect")
	default:
		return errors.New("exa: request failed")
	}
}

// retryWait is how long to wait before retrying a 429: Retry-After (seconds or
// an HTTP date) when present, otherwise a backoff with up to 50% jitter so that
// requests refused together do not return together. ok is false for a header
// that makes no sense.
func retryWait(retryAfter string, attempt int, now time.Time) (wait time.Duration, ok bool) {
	retryAfter = strings.TrimSpace(retryAfter)
	if retryAfter == "" {
		base := retryBackoff << attempt
		return base + time.Duration(rand.Int63n(int64(base)/2+1)), true
	}
	if secs, err := strconv.Atoi(retryAfter); err == nil {
		// The upper bound keeps the multiplication from overflowing.
		return time.Duration(min(secs, 3600)) * time.Second, secs >= 0
	}
	if at, err := http.ParseTime(retryAfter); err == nil {
		return max(0, at.Sub(now)), true
	}
	return 0, false
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
