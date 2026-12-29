package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-tool-server/internal/exa"
	"github.com/0gfoundation/0g-tool-server/internal/websearch"
)

// marker is in every query and every upstream body; it may appear only in a
// successful response and in what Exa receives.
const marker = "zqxmarker7731"

type result struct {
	status   int
	body     string
	log      string
	upstream []string // bodies Exa received
}

// do sends body to a server whose Exa answers with h.
func do(t *testing.T, h http.HandlerFunc, body string) result {
	t.Helper()
	var res result
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		res.upstream = append(res.upstream, string(b))
		h(w, r)
	}))
	defer fake.Close()
	client, err := exa.New(fake.URL, "secret-key-value", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.status, res.body, res.log = serve(client, body)
	if strings.Contains(res.log+res.body, "secret-key-value") {
		t.Error("the API key leaked")
	}
	return res
}

func serve(s websearch.Searcher, body string) (int, string, string) {
	var log bytes.Buffer
	w := httptest.NewRecorder()
	New(slog.New(slog.NewJSONHandler(&log, nil)), websearch.New(s)).
		ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/tools/run", strings.NewReader(body)))
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		panic("Content-Type is " + ct)
	}
	return w.Code, strings.TrimSpace(w.Body.String()), log.String()
}

func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

func search(query string) string {
	b, _ := json.Marshal(map[string]any{"tool": "web-search", "input": map[string]string{"query": query}})
	return string(b)
}

// logged decodes the single log line.
func logged(t *testing.T, line string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatalf("log is not one JSON line: %q", line)
	}
	delete(m, "time")
	delete(m, "duration_ms")
	return m
}

func TestSuccess(t *testing.T) {
	res := do(t, answer(200, `{"results":[{"title":"T <1>","url":"https://example.com/?a=1&b=2","highlights":["about `+marker+`"],"publishedDate":"2026-09-30T00:00:00Z"},{"url":"https://example.com/2"}]}`),
		search("  "+marker+" a@b.com (415) 555-0123 password=hunter2 10.0.0.5 c@d.com  "))

	clean := marker + " password"
	wantUp := `{"query":"` + clean + `","type":"auto","numResults":5,"contents":{"highlights":{"query":"` + clean + `","maxCharacters":800}}}`
	if len(res.upstream) != 1 || res.upstream[0] != wantUp {
		t.Errorf("Exa received %q\nwant         %q", res.upstream, wantUp)
	}

	var got, want any
	wantBody := `{"tool":"web-search","output":{"sent_query":"` + clean + `",
		"redactions":[{"type":"secret","count":1},{"type":"email","count":2},{"type":"phone","count":1},{"type":"private_ip","count":1}],
		"results":[{"title":"T <1>","url":"https://example.com/?a=1&b=2","content":"about ` + marker + `","published_date":"2026-09-30"},
		{"title":"","url":"https://example.com/2","content":""}]},"usage":{"units":1}}`
	if err := json.Unmarshal([]byte(wantBody), &want); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(res.body), &got)
	if g, w := mustJSON(got), mustJSON(want); res.status != 200 || g != w {
		t.Errorf("response = %d %s\nwant       %s", res.status, g, w)
	}

	const wantLog = `{"code":"","level":"INFO","msg":"tool run","reason":"","redactions":{"email":2,"phone":1,"private_ip":1,"secret":1},"status":200,"tool":"web-search","units":1}`
	if g := mustJSON(logged(t, res.log)); g != wantLog {
		t.Errorf("log = %s\nwant  %s", g, wantLog)
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestNoResults(t *testing.T) {
	res := do(t, answer(200, `{"results":[]}`), search("nothing here"))
	want := `{"tool":"web-search","output":{"sent_query":"nothing here","redactions":[],"results":[]},"usage":{"units":0}}`
	if res.status != 200 || res.body != want {
		t.Errorf("response = %d %s\nwant       %s", res.status, res.body, want)
	}
	if u := logged(t, res.log)["units"]; u != 0.0 {
		t.Errorf("logged units = %v", u)
	}
}

func TestErrors(t *testing.T) {
	// The reasons logged for a request without a usable "tool", or with "model"
	// (one from a broker of the old version).
	reasons := map[string]string{
		"no tool": "no tool name", "null tool": "no tool name", "empty tool": "no tool name", "tool in capitals": "no tool name",
		"tool of another type": "no tool name",
		"model":                "request with model", "model and tool": "request with model", "tool and null model": "request with model",
	}
	unused := func(w http.ResponseWriter, _ *http.Request) { t.Error("Exa was called"); w.WriteHeader(500) }
	echo := func(status int) http.HandlerFunc { return answer(status, marker) }
	for _, c := range []struct {
		name, body string
		exa        http.HandlerFunc
		status     int
		code, tool string
	}{
		{"unknown tool", `{"tool":"` + marker + `","input":{"query":"x"}}`, unused, 404, "unknown_tool", ""},
		{"unknown tool, other input", `{"tool":"web-fetch","input":["` + marker + `"]}`, unused, 404, "unknown_tool", ""},
		{"empty tool", `{"tool":"","input":{"query":"` + marker + `"}}`, unused, 400, "invalid_tool_input", ""},
		{"no tool", `{"input":{"query":"` + marker + `"}}`, unused, 400, "invalid_tool_input", ""},
		{"null tool", `{"tool":null,"input":{"query":"` + marker + `"}}`, unused, 400, "invalid_tool_input", ""},
		{"tool in capitals", `{"Tool":"web-search","input":{"query":"` + marker + `"}}`, unused, 400, "invalid_tool_input", ""},
		// The format before: a broker of the old version.
		{"model", `{"model":"web-search","input":{"query":"` + marker + `"}}`, unused, 400, "invalid_tool_input", ""},
		{"model and tool", `{"model":"web-search","tool":"web-search","input":{"query":"` + marker + `"}}`, unused, 400, "invalid_tool_input", ""},
		{"tool and null model", `{"tool":"web-search","model":null,"input":{"query":"` + marker + `"}}`, unused, 400, "invalid_tool_input", ""},
		{"null body", `null`, unused, 400, "invalid_tool_input", ""},
		{"array body", `["` + marker + `"]`, unused, 400, "invalid_tool_input", ""},
		{"not json", marker, unused, 400, "invalid_tool_input", ""},
		{"trailing data", search(marker) + "{}", unused, 400, "invalid_tool_input", ""},
		{"empty body", "", unused, 400, "invalid_tool_input", ""},
		{"tool of another type", `{"tool":["` + marker + `"]}`, unused, 400, "invalid_tool_input", ""},
		{"body too large", search(marker + strings.Repeat(" ", 16<<10)), unused, 400, "invalid_tool_input", ""},
		{"no input", `{"tool":"web-search"}`, unused, 400, "invalid_tool_input", "web-search"},
		{"null input", `{"tool":"web-search","input":null}`, unused, 400, "invalid_tool_input", "web-search"},
		{"input in capitals", `{"tool":"web-search","Input":{"query":"` + marker + `"}}`, unused, 400, "invalid_tool_input", "web-search"},
		{"query of another type", `{"tool":"web-search","input":{"query":["` + marker + `"]}}`, unused, 400, "invalid_tool_input", "web-search"},
		{"blank query", search(" \n\u3000 "), unused, 400, "invalid_tool_input", "web-search"},
		// Redaction would shorten it to a valid length.
		{"too long before redaction", search(marker + strings.Repeat(" a@b.com", 60)), unused, 400, "invalid_tool_input", "web-search"},
		{"401 characters", search(marker + strings.Repeat("搜", 401-len(marker))), unused, 400, "invalid_tool_input", "web-search"},
		{"nothing left", search(marker + "@example.com"), unused, 400, "query_empty_after_redaction", "web-search"},
		{"exa 500", search(marker), echo(500), 502, "tool_backend_failed", "web-search"},
		{"exa 401", search(marker), echo(401), 502, "tool_backend_failed", "web-search"},
		{"exa 400", search(marker), echo(400), 400, "invalid_tool_input", "web-search"},
		{"exa 403 for the content", search(marker), answer(403, `{"error":"`+marker+`","tag":"PROHIBITED_CONTENT"}`), 400, "invalid_tool_input", "web-search"},
		{"exa 429", search(marker), func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "0")
			echo(429)(w, nil)
		}, 502, "tool_backend_failed", "web-search"},
		{"exa garbage", search(marker), echo(200), 502, "tool_backend_failed", "web-search"},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := do(t, c.exa, c.body)
			checkError(t, res.status, res.body, res.log, c.status, c.code, c.tool)
			reason := logged(t, res.log)["reason"]
			if strings.HasPrefix(c.name, "exa ") {
				if reason == "" {
					t.Errorf("log = %s, want a reason", res.log)
				}
			} else if want := reasons[c.name]; reason != want {
				t.Errorf("reason = %v, want %q", reason, want)
			}
		})
	}
}

func checkError(t *testing.T, status int, body, log string, wantStatus int, code, tool string) {
	t.Helper()
	var got struct {
		Error struct{ Message, Type, Code string }
	}
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	wantType := "invalid_request_error"
	if wantStatus == 502 {
		wantType = "api_error"
	}
	if status != wantStatus || got.Error.Code != code || got.Error.Message == "" || got.Error.Type != wantType {
		t.Errorf("response = %d %s, want %d %s", status, body, wantStatus, code)
	}
	line := logged(t, log)
	if line["status"] != float64(wantStatus) || line["code"] != code || line["tool"] != tool || line["units"] != 0.0 {
		t.Errorf("log = %s", log)
	}
	// A cause is logged for a 502, and for a 400 only when it came from Exa, or
	// when the request names no tool or names it by "model".
	reason, _ := line["reason"].(string)
	allowed := strings.HasPrefix(reason, "exa: search refused") || reason == "no tool name" || reason == "request with model"
	if wantStatus == 502 && (reason == "" || allowed) || wantStatus != 502 && reason != "" && !allowed {
		t.Errorf("reason = %q", line["reason"])
	}
	if strings.Contains(body+log, marker) {
		t.Errorf("the query leaked:\n%s\n%s", body, log)
	}
}

func TestLongestQuery(t *testing.T) {
	q := strings.Repeat("搜", 400)
	if res := do(t, answer(200, `{"results":[]}`), search(" "+q+" ")); res.status != 200 || !strings.Contains(res.upstream[0], q) {
		t.Errorf("response = %d %s", res.status, res.body)
	}
	// The same as JSON escapes of 12 bytes each, the longest form there is.
	body := `{"tool":"web-search","input":{"query":"` + strings.Repeat(`\ud83d\ude00`, 400) + `"}}`
	if res := do(t, answer(200, `{"results":[]}`), body); res.status != 200 {
		t.Errorf("response = %d %s", res.status, res.body)
	}
}

type searchFunc func(string) ([]exa.Result, error)

func (f searchFunc) Search(_ context.Context, q string) ([]exa.Result, error) { return f(q) }

func TestPanic(t *testing.T) {
	status, body, log := serve(searchFunc(func(q string) ([]exa.Result, error) { panic("about " + q) }), search(marker))
	checkError(t, status, body, log, 502, "tool_backend_failed", "web-search")
	if r, _ := logged(t, log)["reason"].(string); !strings.HasPrefix(r, "panic at github.com/0gfoundation/0g-tool-server/internal/server.TestPanic") {
		t.Errorf("reason = %q", r)
	}
}

// TestCallerGone checks that a caller who leaves also ends the search.
func TestCallerGone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := ctxFunc(func(ctx context.Context) error { return ctx.Err() })
	var log bytes.Buffer
	New(slog.New(slog.NewJSONHandler(&log, nil)), websearch.New(s)).ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodPost, "/tools/run", strings.NewReader(search(marker))).WithContext(ctx))
	if r := logged(t, log.String())["reason"]; r != context.Canceled.Error() {
		t.Errorf("reason = %q", r)
	}
}

type ctxFunc func(context.Context) error

func (f ctxFunc) Search(ctx context.Context, _ string) ([]exa.Result, error) { return nil, f(ctx) }

func TestOtherRoutes(t *testing.T) {
	var log bytes.Buffer
	h := New(slog.New(slog.NewJSONHandler(&log, nil)))
	for _, c := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/healthz", 200}, {"GET", "/tools/run", 405}, {"POST", "/", 404},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, c.path, nil))
		if w.Code != c.status {
			t.Errorf("%s %s = %d, want %d", c.method, c.path, w.Code, c.status)
		}
	}
	if log.Len() > 0 {
		t.Errorf("logged %s", &log)
	}
}

// A result with no URL or one that is too long is left out; with none left,
// nothing is charged.
func TestResultsLeftOut(t *testing.T) {
	long := `{"url":"https://a.example/` + strings.Repeat("a", 2048) + `","title":"t","text":"x"}`
	short := `{"url":"https://b.example/","title":"t","text":"x"}`
	for _, c := range []struct {
		name    string
		results string
		want    int
	}{
		{"only long", long, 0},
		{"one of two", long + "," + short, 1},
		{"five without a url", `{},{"url":null},{"url":""},{"url":" "},{"title":"t","text":"x"}`, 0},
		{"no url and one", `{},` + short, 1},
		{"only a url", `{"url":"https://b.example/"}`, 1},
		{"invisible url", `{"url":"\u200b"}`, 0},
		// Exa gave 6: the sixth does not take the place of the five left out.
		{"no refill", `{},{},{},{},{},` + short, 0},
		{"spaces around", `{"url":" https://b.example/ "}`, 1},
	} {
		res := do(t, answer(200, `{"results":[`+c.results+`]}`), search("q"))
		var body struct {
			Output struct {
				Results []struct{ URL string } `json:"results"`
			} `json:"output"`
			Usage struct{ Units *int } `json:"usage"`
		}
		if res.status != 200 || json.Unmarshal([]byte(res.body), &body) != nil || body.Output.Results == nil ||
			len(body.Output.Results) != c.want || body.Usage.Units == nil || *body.Usage.Units != c.want {
			t.Errorf("%s: response = %d %.200s", c.name, res.status, res.body)
		} else if c.want == 1 && body.Output.Results[0].URL != "https://b.example/" {
			t.Errorf("%s: url = %.40s", c.name, body.Output.Results[0].URL)
		}
		if u := logged(t, res.log)["units"]; u != float64(c.want) {
			t.Errorf("%s: logged units = %v", c.name, u)
		}
	}
}
