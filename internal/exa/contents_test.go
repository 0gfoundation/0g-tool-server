package exa

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestFetch(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/contents" || r.Header.Get("x-api-key") != "test-key" {
			t.Errorf("request = %s %s %v", r.Method, r.URL.Path, r.Header)
		}
		body, _ := io.ReadAll(r.Body)
		if want := `{"urls":["https://a.example/"],"text":{"maxCharacters":101},"livecrawlTimeout":10000}`; string(body) != want {
			t.Errorf("body = %s\nwant   %s", body, want)
		}
		io.WriteString(w, `{"results":[{"id":"https://a.example/","title":"A","text":" body\n"}],"statuses":[{"status":"success"}]}`)
	})
	if got, err := c.Fetch(context.Background(), "https://a.example/", 100); err != nil || got != (Page{"A", "body", false}) {
		t.Errorf("Fetch = %+v, %v", got, err)
	}
}

func TestFetchCuts(t *testing.T) {
	for _, c := range []struct {
		name, text string // text is JSON
		max        int
		want       string
		truncated  bool
	}{
		{"at the limit", "字字字", 3, "字字字", false},
		{"one more", "字字字字", 3, "字字字", true},
		{"far more", strings.Repeat("字", 5000), 3, "字字字", true},
		{"starts with space", `\n\n  ab`, 1, "a", true},
		// Exa counts an emoji as 2, so its 4 for a limit of 3 are 2 characters.
		{"emoji", "😀😀", 3, "😀😀", true},
		{"half an emoji", `ab😀\ud83d`, 4, "ab😀", true},
	} {
		client, _ := newTest(t, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"results":[{"title":"%s","text":"%s"}]}`, strings.Repeat("t", 2000), c.text)
		})
		got, err := client.Fetch(context.Background(), "https://a.example/", c.max)
		if err != nil || got.Text != c.want || got.Truncated != c.truncated || len(got.Title) != maxTitleChars {
			t.Errorf("%s: %.40q %t %v, want %q %t", c.name, got.Text, got.Truncated, err, c.want, c.truncated)
		}
	}
}

func TestFetchErrors(t *testing.T) {
	for _, c := range []struct {
		name string
		h    http.HandlerFunc
		want string
		is   error
	}{
		{"not opened", reply(200, `{"results":[],"statuses":[{"id":"`+marker+`","status":"error","error":{"tag":"CRAWL_NOT_FOUND"}}]}`), "exa: page unavailable", ErrPageUnavailable},
		{"no text", reply(200, `{"results":[{"title":"`+marker+`","text":" \n"}]}`), "exa: page unavailable", ErrPageUnavailable},
		{"null text", reply(200, `{"results":[{"title":"`+marker+`","text":null}]}`), "exa: page unavailable", ErrPageUnavailable},
		{"no results field", reply(200, `{"error":"`+marker+`"}`), "exa: response without results", nil},
		{"not json", reply(200, marker), "exa: invalid response body", nil},
		{"too large", reply(200, strings.Repeat(" ", maxPageBody+1)), "exa: response too large", nil},
		{"400", reply(400, marker), "exa: search refused: status 400", ErrRefused},
		{"403 for the content", reply(403, `{"error":"`+marker+`","tag":"PROHIBITED_CONTENT"}`), "exa: search refused: status 403", ErrRefused},
		{"403 for the key", reply(403, marker), "exa: status 403", nil},
		{"429", reply(429, marker), "exa: status 429", nil},
		{"500", reply(500, marker), "exa: status 500", nil},
		{"redirect", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/"+marker, 307) }, "exa: status 307", nil},
	} {
		client, _ := newTest(t, c.h)
		_, err := client.Fetch(context.Background(), "https://a.example/"+marker, 10)
		if err == nil || err.Error() != c.want || c.is != nil && !errors.Is(err, c.is) || c.is == nil && (errors.Is(err, ErrRefused) || errors.Is(err, ErrPageUnavailable)) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

// TestFetchDeadline checks that a fetch may take longer than a search, and that
// its own limit covers the retries.
func TestFetchDeadline(t *testing.T) {
	c, waits := newTest(t, nil)
	var left []time.Duration
	c.fetch.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		d, ok := r.Context().Deadline()
		if !ok {
			t.Fatal("no deadline")
		}
		left = append(left, time.Until(d))
		return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"1"}}, Body: http.NoBody}, nil
	})
	sleep := c.sleep
	c.sleep = func(ctx context.Context, d time.Duration) error {
		time.Sleep(20 * time.Millisecond)
		return sleep(ctx, d)
	}
	_, err := c.Fetch(context.Background(), "https://a.example/", 10)
	wantErr(t, err, "exa: status 429")
	if len(left) != 3 || len(*waits) != 2 || left[0] > MaxFetchDuration || left[0] < MaxFetchDuration-time.Second || left[2] > left[0]-40*time.Millisecond {
		t.Errorf("time left per attempt = %v, waits = %v", left, *waits)
	}
	if c.fetch.Timeout != 0 {
		t.Errorf("Timeout = %v", c.fetch.Timeout)
	}

	c.fetch.Transport = roundTrip(func(r *http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded })
	_, err = c.Fetch(context.Background(), "https://a.example/", 10)
	wantErr(t, err, "exa: timeout")
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
