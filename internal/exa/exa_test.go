package exa

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const marker = "zqx-marker-7731"

// newTest returns a client for h that records its waits instead of sleeping.
func newTest(t *testing.T, h http.HandlerFunc) (*Client, *[]time.Duration) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL+"/", "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	waits := &[]time.Duration{}
	c.sleep = func(_ context.Context, d time.Duration) error { *waits = append(*waits, d); return nil }
	return c, waits
}

func wantErr(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
}

func TestNew(t *testing.T) {
	for _, u := range []string{"", "api.exa.ai", "ftp://api.exa.ai", "https://", "http://a b\x7f"} {
		if _, err := New(u, "k", x509.NewCertPool()); err == nil {
			t.Errorf("New(%q) succeeded", u)
		}
	}
	if _, err := New("https://api.exa.ai", "", x509.NewCertPool()); err == nil {
		t.Error("New without a key succeeded")
	}
	if _, err := New("https://api.exa.ai", "k", nil); err == nil {
		t.Error("New for https without root certificates succeeded")
	}
	roots := x509.NewCertPool()
	c, err := New("https://api.exa.ai", "k", roots)
	if err != nil || c.http.Timeout != 5*time.Second {
		t.Fatalf("New = %+v, %v; want a timeout of 5s", c, err)
	}
	for name, client := range map[string]*http.Client{"search": c.http, "contents": c.fetch} {
		tr := client.Transport.(*http.Transport)
		if tr.Proxy != nil {
			t.Errorf("%s: may use a proxy", name)
		}
		if tr.TLSClientConfig.RootCAs != roots || tr.TLSClientConfig.InsecureSkipVerify {
			t.Errorf("%s: does not check certificates against the given roots", name)
		}
	}
}

func TestSearch(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/search" || r.Header.Get("x-api-key") != "test-key" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("request = %s %s %v", r.Method, r.URL.Path, r.Header)
		}
		body, _ := io.ReadAll(r.Body)
		want := `{"query":"go release","type":"auto","numResults":5,"contents":{"highlights":{"query":"go release","maxCharacters":800}}}`
		if string(body) != want {
			t.Errorf("body = %s\nwant   %s", body, want)
		}
		io.WriteString(w, `{"results":[
			{"title":"A","url":"https://a","highlights":[" one ","two "],"text":"unused","publishedDate":"2026-09-30T12:00:00.000Z"},
			{"title":"B","url":"https://b","text":" body ","publishedDate":"2026-09-31"},
			{"title":null,"url":"https://c","publishedDate":"2026"},
			{"url":"https://d","publishedDate":null},{"url":"https://e"},{"url":"https://sixth"}]}`)
	})
	got, err := c.Search(context.Background(), "go release")
	want := []Result{
		{"A", "https://a", "one  two", "2026-09-30"}, {"B", "https://b", "body", ""}, {URL: "https://c"}, {URL: "https://d"}, {URL: "https://e"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Search = %+v, %v\nwant     %+v", got, err, want)
	}
}

func TestRetry(t *testing.T) {
	for _, c := range []struct {
		name       string
		refusals   int // 429s before a success
		retryAfter string
		attempts   int
		waits      []time.Duration // nil: only the bounds are checked
		ok         bool
	}{
		{"one", 1, "1", 2, []time.Duration{time.Second}, true},
		{"two, using up the budget", 2, "1", 3, []time.Duration{time.Second, time.Second}, true},
		{"second wait over the budget", 2, "2", 2, []time.Duration{2 * time.Second}, false},
		{"three", 3, "0", 3, []time.Duration{0, 0}, false},
		{"longer than the budget", 1, "3", 1, []time.Duration{}, false},
		{"no header", 2, "", 3, nil, true},
		{"bad header", 1, "soon", 1, []time.Duration{}, false},
		{"negative header", 1, "-1", 1, []time.Duration{}, false},
		{"huge header", 1, "9223372036854775807", 1, []time.Duration{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			attempts := 0
			client, waits := newTest(t, func(w http.ResponseWriter, r *http.Request) {
				if body, _ := io.ReadAll(r.Body); !strings.Contains(string(body), marker) {
					t.Errorf("attempt without its body: %s", body)
				}
				if attempts++; attempts <= c.refusals {
					if c.retryAfter != "" {
						w.Header().Set("Retry-After", c.retryAfter)
					}
					w.WriteHeader(http.StatusTooManyRequests)
					io.WriteString(w, marker)
					return
				}
				io.WriteString(w, `{"results":[]}`)
			})
			got, err := client.Search(context.Background(), marker)
			if c.ok && (err != nil || got == nil) {
				t.Errorf("Search = %v, %v", got, err)
			}
			if !c.ok {
				wantErr(t, err, "exa: status 429")
			}
			if attempts != c.attempts {
				t.Errorf("attempts = %d, want %d", attempts, c.attempts)
			}
			if c.waits != nil && !reflect.DeepEqual(*waits, c.waits) {
				t.Errorf("waits = %v, want %v", *waits, c.waits)
			}
			for i, w := range *waits {
				if base := retryBackoff << i; c.waits == nil && (w < base || w > base*3/2) {
					t.Errorf("wait %d = %v, want %v to %v", i, w, base, base*3/2)
				}
			}
		})
	}
}

func TestRetryWaitDate(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	for _, d := range []time.Duration{time.Second, 0, -time.Minute} {
		got, ok := retryWait(now.Add(d).Format(http.TimeFormat), 0, now)
		if !ok || got != max(0, d) {
			t.Errorf("date %v away: %v, %v", d, got, ok)
		}
	}
}

func TestRetryStopsWithContext(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) })
	c.sleep = sleep
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Search(ctx, marker)
	wantErr(t, err, "exa: status 429")
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Errorf("took %v", d)
	}
	if err := sleep(context.Background(), time.Millisecond); err != nil {
		t.Error(err)
	}
}

func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, body, status) }
}

// TestErrors checks that whatever Exa does, the error is one of ours, and that
// none of these is tried again.
func TestErrors(t *testing.T) {
	for _, c := range []struct {
		name string
		h    http.HandlerFunc
		want string
	}{
		{"500", func(w http.ResponseWriter, r *http.Request) { http.Error(w, marker, 500) }, "exa: status 500"},
		{"400", reply(400, marker), "exa: search refused: status 400"},
		{"422", reply(422, marker), "exa: search refused: status 422"},
		{"403 for the content", reply(403, `{"error":"`+marker+`","tag":"PROHIBITED_CONTENT"}`), "exa: search refused: status 403"},
		{"403 with a long body", reply(403, `{"error":"`+strings.Repeat("x", maxErrorBody-100)+marker+`","tag":"PROHIBITED_CONTENT"}`), "exa: search refused: status 403"},
		{"403 with an endless body", reply(403, `{"tag":"PROHIBITED_CONTENT"}`+strings.Repeat(" ", maxErrorBody)+marker), "exa: search refused: status 403"},
		{"400 cut off", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(400)
			io.WriteString(w, marker)
		}, "exa: search refused: status 400"},
		{"404", reply(404, marker), "exa: status 404"},
		{"413", reply(413, marker), "exa: status 413"},
		{"403 for the key", reply(403, `{"error":"`+marker+`","tag":"FORBIDDEN"}`), "exa: status 403"},
		{"403 without json", reply(403, "PROHIBITED_CONTENT"), "exa: status 403"},
		{"401", reply(401, `{"tag":"PROHIBITED_CONTENT"}`), "exa: status 401"},
		{"402", reply(402, marker), "exa: status 402"},
		{"redirect", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/"+marker, 307) }, "exa: status 307"},
		{"not json", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, marker) }, "exa: invalid response body"},
		{"wrong type", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"results":"`+marker+`"}`) }, "exa: invalid response body"},
		{"no results field", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"error":"`+marker+`"}`) }, "exa: response without results"},
		{"too large", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, strings.Repeat(" ", maxBody+1)) }, "exa: response too large"},
		{"timeout", func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, "exa: timeout"},
		{"cut off", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "100")
			io.WriteString(w, marker)
		}, "exa: request failed"},
		{"not http", func(w http.ResponseWriter, r *http.Request) {
			conn, _, _ := w.(http.Hijacker).Hijack()
			fmt.Fprint(conn, marker+"\r\n\r\n")
			conn.Close()
		}, "exa: request failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var attempts atomic.Int32
			client, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				io.Copy(io.Discard, r.Body) // lets the server notice a closed connection
				c.h(w, r)
			})
			client.http.Timeout = 300 * time.Millisecond
			_, err := client.Search(context.Background(), marker)
			wantErr(t, err, c.want)
			if refused := strings.HasPrefix(c.want, "exa: search refused"); errors.Is(err, ErrRefused) != refused {
				t.Errorf("is ErrRefused = %t, want %t", !refused, refused)
			}
			if n := attempts.Load(); n != 1 {
				t.Errorf("attempts = %d, want 1", n)
			}
		})
	}

	c, _ := New("http://127.0.0.1:1/"+marker, "k", nil)
	_, err := c.Search(context.Background(), marker)
	wantErr(t, err, "exa: cannot connect")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = c.Search(ctx, marker)
	wantErr(t, err, "exa: canceled")
	if errors.Unwrap(err) != nil {
		t.Error("error wraps the original")
	}
}

func TestSearchCutsLongContent(t *testing.T) {
	long := strings.Repeat("字", highlightChars)
	c, _ := newTest(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"results":[{"url":"https://a.example/","highlights":[%q]},{"url":"https://b.example/","highlights":[%q]},{"url":"https://c.example/","text":%q}]}`, long, long+"多", long+"多")
	})
	got, err := c.Search(context.Background(), "q")
	if err != nil || len(got) != 3 {
		t.Fatalf("Search = %d results, %v", len(got), err)
	}
	for i, r := range got {
		if r.Content != long {
			t.Errorf("result %d has %d characters, want %d", i, len([]rune(r.Content)), highlightChars)
		}
	}
}

func TestSearchCutsLongTitle(t *testing.T) {
	// The limit the README states. Characters of 3 and 4 bytes, so that a cut
	// by bytes would split one.
	const titleChars = 1000
	title := strings.Repeat("字", titleChars-1) + "😀"
	c, _ := newTest(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"results":[{"url":"https://a.example/","title":%q,"text":"x"},{"url":"https://b.example/","title":%q,"text":"x"}]}`, title, title+"多")
	})
	got, err := c.Search(context.Background(), "q")
	if err != nil || len(got) != 2 {
		t.Fatalf("Search = %d results, %v", len(got), err)
	}
	for i, r := range got {
		if r.Title != title {
			t.Errorf("result %d: title of %d characters, want %d", i, len([]rune(r.Title)), titleChars)
		}
	}
}

func TestSearchLeavesOutLongURL(t *testing.T) {
	// The limit the README states, in characters of 4 bytes, so that counting
	// bytes would leave out the one at the limit.
	const urlChars = 2048
	const prefix = "https://a.example/"
	atLimit := prefix + strings.Repeat("😀", urlChars-len(prefix))
	for _, c := range []struct {
		name string
		urls []string
		want []string
	}{
		{"at the limit", []string{atLimit}, []string{atLimit}},
		{"one more", []string{atLimit + "a"}, nil},
		{"spaces around do not count", []string{" " + atLimit + "\u200b"}, []string{atLimit}},
		{"among others", []string{"https://b.example/", atLimit + "a", "https://c.example/"}, []string{"https://b.example/", "https://c.example/"}},
	} {
		client, _ := newTest(t, func(w http.ResponseWriter, _ *http.Request) {
			var b strings.Builder
			for i, u := range c.urls {
				if i > 0 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, `{"url":%q,"title":"t","text":"x"}`, u)
			}
			fmt.Fprintf(w, `{"results":[%s]}`, b.String())
		})
		got, err := client.Search(context.Background(), "q")
		if err != nil || got == nil {
			t.Errorf("%s: Search = %v, %v; want results, maybe none", c.name, got, err)
			continue
		}
		var urls []string
		for _, r := range got {
			urls = append(urls, r.URL)
		}
		if !reflect.DeepEqual(urls, c.want) {
			t.Errorf("%s: %d urls of %v characters, want %d", c.name, len(urls), runeCounts(urls), len(c.want))
		}
	}
}

func TestSearchLeavesOutNoURL(t *testing.T) {
	for _, c := range []struct {
		name    string
		results string
		want    []string
	}{
		{"empty object", `{}`, nil},
		{"null url", `{"url":null,"title":"t","text":"x"}`, nil},
		{"empty url", `{"url":"","title":"t","text":"x"}`, nil},
		{"only spaces", `{"url":" \t\n","title":"t","text":"x"}`, nil},
		{"no url but a title", `{"title":"t","highlights":["h"]}`, nil},
		{"unicode spaces", `{"url":"\u00a0\u3000","title":"t","text":"x"}`, nil},
		{"invisible", `{"url":"\u200b\ufeff\u0000\u007f","title":"t","text":"x"}`, nil},
		{"spaces around", `{"url":" \u200bhttps://a.example/\t\n"}`, []string{"https://a.example/"}},
		{"all five empty", `{},{},{"url":""},{"url":null},{"url":" "}`, nil},
		{"only a url", `{"url":"https://a.example/"}`, []string{"https://a.example/"}},
		{"among others", `{"url":"https://a.example/"},{},{"url":"https://b.example/"}`, []string{"https://a.example/", "https://b.example/"}},
		// The sixth is not asked for: it does not take the place of the empty one.
		{"no refill", `{},{"url":"https://a.example/"},{"url":"https://b.example/"},{"url":"https://c.example/"},{"url":"https://d.example/"},{"url":"https://e.example/"}`,
			[]string{"https://a.example/", "https://b.example/", "https://c.example/", "https://d.example/"}},
	} {
		client, _ := newTest(t, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"results":[%s]}`, c.results)
		})
		got, err := client.Search(context.Background(), "q")
		if err != nil || got == nil {
			t.Errorf("%s: Search = %v, %v; want results, maybe none", c.name, got, err)
			continue
		}
		var urls []string
		for _, r := range got {
			urls = append(urls, r.URL)
		}
		if !reflect.DeepEqual(urls, c.want) {
			t.Errorf("%s: urls = %q, want %q", c.name, urls, c.want)
		}
	}
}

// TestSearchTrimsEveryKind tries one character of each kind blank covers, at
// either end, so that a list of only some of them would not pass.
func TestSearchTrimsEveryKind(t *testing.T) {
	const link = "https://a.example/"
	for _, r := range []rune{
		' ', '\u00a0', '\u3000', '\u2028', '\u0085', // whitespace
		'\u0000', '\u001f', '\u007f', '\u0080', '\u009f', // control
		'\u00ad', '\u200b', '\u200e', '\u2060', '\u202e', '\ufeff', // format
	} {
		for _, u := range []string{string(r), string(r) + link, link + string(r)} {
			client, _ := newTest(t, func(w http.ResponseWriter, _ *http.Request) {
				b, _ := json.Marshal(map[string]any{"results": []map[string]string{{"url": u}}})
				w.Write(b)
			})
			got, err := client.Search(context.Background(), "q")
			want := 1
			if u == string(r) {
				want = 0
			}
			if err != nil || len(got) != want || want == 1 && got[0].URL != link {
				t.Errorf("%U in %q: Search = %q, %v", r, u, got, err)
			}
		}
	}
}

func runeCounts(ss []string) []int {
	n := make([]int, len(ss))
	for i, s := range ss {
		n[i] = len([]rune(s))
	}
	return n
}
