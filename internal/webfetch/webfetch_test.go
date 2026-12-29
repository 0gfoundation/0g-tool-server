package webfetch_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-tool-server/internal/exa"
	"github.com/0gfoundation/0g-tool-server/internal/server"
	"github.com/0gfoundation/0g-tool-server/internal/webfetch"
)

// marker is in every link and everything Exa sends; it may appear only in a
// successful response and in what Exa receives.
const marker = "zqxmarker7731"

const link = "https://example.com/" + marker

func request(input string) string { return `{"tool":"web-fetch","input":` + input + `}` }

// TestTool runs the tool in the server, against a fake Exa.
func TestTool(t *testing.T) {
	page := func(text string) string { return `{"results":[{"title":"T ` + marker + `","text":"` + text + `"}]}` }
	const ok = `{"url":"` + link + `"}`
	for _, c := range []struct {
		name, input string
		exaStatus   int // 0: Exa must not be called
		exaBody     string
		status      int
		want        string // the output, or the error code
		units       float64
		reason      string
		maxChars    float64 // that Exa receives, if not 0
	}{
		{"page", ok, 200, page(marker), 200, `{"fetch_error":null,"text":"` + marker + `","title":"T ` + marker + `","truncated":false,"url":"` + link + `"}`, 1, "", 20001},
		{"cut", `{"url":"` + link + `","max_chars":3}`, 200, page("abcd"), 200, `{"fetch_error":null,"text":"abc","title":"T ` + marker + `","truncated":true,"url":"` + link + `"}`, 1, "", 4},
		{"most characters", `{"url":"` + link + `","max_chars":100000}`, 200, page("a"), 200, `{"fetch_error":null,"text":"a","title":"T ` + marker + `","truncated":false,"url":"` + link + `"}`, 1, "", 100001},
		{"null max_chars", `{"url":"` + link + `","max_chars":null}`, 200, page("a"), 200, `{"fetch_error":null,"text":"a","title":"T ` + marker + `","truncated":false,"url":"` + link + `"}`, 1, "", 20001},
		{"not opened", ok, 200, `{"results":[],"statuses":[{"id":"` + marker + `","status":"error"}]}`, 200, `{"fetch_error":"page_unavailable","text":"","title":"","truncated":false,"url":"` + link + `"}`, 0, "", 0},
		{"no text", ok, 200, page(" "), 200, `{"fetch_error":"page_unavailable","text":"","title":"","truncated":false,"url":"` + link + `"}`, 0, "", 0},

		{"no input", `null`, 0, "", 400, "invalid_tool_input", 0, "", 0},
		{"input of another type", `["` + marker + `"]`, 0, "", 400, "invalid_tool_input", 0, "", 0},
		{"url of another type", `{"url":["` + link + `"]}`, 0, "", 400, "invalid_tool_input", 0, "", 0},
		{"no url", `{}`, 0, "", 400, "invalid_tool_input", 0, "", 0},
		{"refused link", `{"url":"` + link + `?token=x"}`, 0, "", 400, "invalid_tool_input", 0, "", 0},
		{"max_chars 0", `{"url":"` + link + `","max_chars":0}`, 0, "", 400, "invalid_tool_input", 0, "", 0},
		{"max_chars -1", `{"url":"` + link + `","max_chars":-1}`, 0, "", 400, "invalid_tool_input", 0, "", 0},
		{"max_chars 100001", `{"url":"` + link + `","max_chars":100001}`, 0, "", 400, "invalid_tool_input", 0, "", 0},
		{"max_chars 1.5", `{"url":"` + link + `","max_chars":1.5}`, 0, "", 400, "invalid_tool_input", 0, "", 0},

		{"exa refuses", ok, 403, `{"error":"` + marker + `","tag":"PROHIBITED_CONTENT"}`, 400, "invalid_tool_input", 0, "exa: search refused: status 403", 0},
		{"exa 422", ok, 422, marker, 400, "invalid_tool_input", 0, "exa: search refused: status 422", 0},
		{"exa 401", ok, 401, marker, 502, "tool_backend_failed", 0, "exa: status 401", 0},
		{"exa 429", ok, 429, marker, 502, "tool_backend_failed", 0, "exa: status 429", 0},
		{"exa 500", ok, 500, marker, 502, "tool_backend_failed", 0, "exa: status 500", 0},
		{"exa garbage", ok, 200, marker, 502, "tool_backend_failed", 0, "exa: invalid response body", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			called := false
			fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				var got struct {
					URLs []string
					Text struct{ MaxCharacters float64 }
				}
				_ = json.NewDecoder(r.Body).Decode(&got)
				if len(got.URLs) != 1 || got.URLs[0] != link || c.maxChars != 0 && got.Text.MaxCharacters != c.maxChars {
					t.Errorf("Exa received %+v", got)
				}
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(c.exaStatus)
				io.WriteString(w, c.exaBody)
			}))
			defer fake.Close()
			client, err := exa.New(fake.URL, "secret-key-value", nil)
			if err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			w := httptest.NewRecorder()
			server.New(slog.New(slog.NewJSONHandler(&log, nil)), webfetch.New(client)).
				ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/tools/run", strings.NewReader(request(c.input))))

			var resp struct {
				Tool   string
				Output map[string]any
				Usage  struct{ Units float64 }
				Error  struct{ Code string }
			}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			got := resp.Error.Code
			if w.Code == 200 {
				if _, has := resp.Output["fetch_error"]; !has {
					resp.Output["fetch_error"] = nil // left out on success
				} else if resp.Output["fetch_error"] == nil {
					t.Error("fetch_error is null, not left out")
				}
				b, _ := json.Marshal(resp.Output)
				got = string(b)
			}
			if w.Code != c.status || got != c.want || resp.Usage.Units != c.units || w.Code == 200 && resp.Tool != "web-fetch" {
				t.Errorf("response = %d %s\nwant       %d %s, %v units", w.Code, w.Body, c.status, c.want, c.units)
			}
			if called != (c.exaStatus != 0) {
				t.Errorf("Exa called: %t", called)
			}
			var line map[string]any
			if err := json.Unmarshal(log.Bytes(), &line); err != nil {
				t.Fatal(err)
			}
			if line["tool"] != "web-fetch" || line["units"] != c.units || line["reason"] != c.reason {
				t.Errorf("log = %s", &log)
			}
			if strings.Contains(log.String(), marker) || w.Code != 200 && strings.Contains(w.Body.String(), marker) {
				t.Errorf("content leaked:\n%s\n%s", w.Body, &log)
			}
			if strings.Contains(log.String()+w.Body.String(), "secret-key-value") {
				t.Error("the API key leaked")
			}
		})
	}
}

// TestLongestInput sends the longest link in the longest form that JSON has.
func TestLongestInput(t *testing.T) {
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"results":[]}`)
	}))
	defer fake.Close()
	client, _ := exa.New(fake.URL, "k", nil)
	body := request(`{"url":"https://a.example/` + strings.Repeat(`\ud83d\ude00`, 2048-18) + `"}`)
	w := httptest.NewRecorder()
	server.New(slog.New(slog.NewJSONHandler(io.Discard, nil)), webfetch.New(client)).
		ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/tools/run", strings.NewReader(body)))
	if w.Code != 200 {
		t.Errorf("response = %d %s", w.Code, w.Body)
	}
}
