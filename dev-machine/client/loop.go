package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/pdfgen"
)

// The gateway's tool loop, end to end: a sealed chat to the new gateway, whose
// model (mockupstream behind the model broker) is scripted with MOCKTOOL lines
// to call the tools, which run on the real tool broker. See compose.gateway.yml.
//
// allTools is set (LOOP_ALL_TOOLS=1, by ctl.sh) when the gateway with all three
// tools on is up: the default gateway is then that one, and the Web Fetch and
// file cases run. Without it they are reported as not covered, and the rest go
// to the Web Search only gateway: a build that has Web Search alone refuses
// tool:web_fetch and tool:file_parse at startup.
var (
	allTools   = env("LOOP_ALL_TOOLS", "") == "1"
	gatewayURL = env("GATEWAY_URL", map[bool]string{true: "http://gateway-new:8080", false: "http://gateway-search:8080"}[allTools])
)

// withAll is test for a case that needs Web Fetch or File Parse on.
func (t *suite) withAll(name string, f func() error) {
	if !allTools {
		t.skip(name, "needs web_fetch or file_parse: not covered by this build")
		return
	}
	t.test(name, f)
}

// searchGatewayURL is the gateway with Web Search only on; mainGatewayURL is main.
var (
	searchGatewayURL = env("SEARCH_GATEWAY_URL", "http://gateway-search:8080")
	mainGatewayURL   = env("MAIN_GATEWAY_URL", "http://gateway-main:8080")
)

const loopModel = "mock-model"

// brokerFilePlaces is maxFileParseConcurrent in broker/config.yaml.
const brokerFilePlaces = 8

// ask is one request to the gateway.
type ask struct {
	anthropic, stream bool
	tools             []string         // 0g tool types, such as 0g:web_search
	clientTools       []string         // function tools of the caller
	system, user      string           // MOCKTOOL lines go in either
	history           []map[string]any // earlier messages, before the user's
	files             [][]byte         // PDFs, after the user text
	filename          string           // of each file, in chat
	gateway           string           // default gatewayURL
	caller            string           // which made-up API key: the gateway caps loops per key
	raw               []byte           // the body, built once (body() otherwise)
}

func (a ask) body() []byte {
	var tools []map[string]any
	for _, t := range a.tools {
		tools = append(tools, map[string]any{"type": t})
	}
	for _, f := range a.clientTools {
		if a.anthropic {
			tools = append(tools, map[string]any{"name": f, "description": "a caller's tool", "input_schema": map[string]any{"type": "object"}})
		} else {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": f, "parameters": map[string]any{"type": "object"}}})
		}
	}
	content := []map[string]any{{"type": "text", "text": a.user}}
	for _, f := range a.files {
		data := base64.StdEncoding.EncodeToString(f)
		if a.anthropic {
			content = append(content, map[string]any{"type": "document", "source": map[string]any{"type": "base64", "media_type": "application/pdf", "data": data}})
		} else {
			content = append(content, map[string]any{"type": "file", "file": map[string]any{"filename": a.filename, "file_data": "data:application/pdf;base64," + data}})
		}
	}
	req := map[string]any{"model": loopModel, "max_tokens": 256, "stream": a.stream}
	if len(tools) > 0 {
		req["tools"] = tools
	}
	msgs := append(slices.Clone(a.history), map[string]any{"role": "user", "content": content})
	if a.system != "" {
		if a.anthropic {
			req["system"] = a.system
		} else {
			msgs = append([]map[string]any{{"role": "system", "content": a.system}}, msgs...)
		}
	}
	req["messages"] = msgs
	b, _ := json.Marshal(req)
	return b
}

func (a ask) path() string {
	if a.anthropic {
		return "/v1/messages"
	}
	return "/v1/chat/completions"
}

// toolEntry is one line of x_0g_tools.
type toolEntry struct {
	Tool      string `json:"tool"`
	Round     int    `json:"round"`
	Units     int    `json:"units"`
	RequestID string `json:"request_id"`
	TotalCost string `json:"total_cost"`
	Currency  string `json:"currency"` // contract 5.7: on every entry with total_cost
}

// answer is the gateway's reply, read whole.
type answer struct {
	status    int
	header    http.Header
	text      string // what the model wrote
	tools     []toolEntry
	comments  []string // SSE comment lines
	ended     bool     // [DONE] or message_stop
	toolsLast bool     // x_0g_tools came just before the end
	code      string   // error code of a refusal
	firstByte time.Duration
	firstText time.Duration // first content
	took      time.Duration
	// modelCalls and toolRuns are set by sendCounted: routershim's counts
	// meanwhile.
	modelCalls, toolRuns int
}

// sendCounted is sendAsk, with routershim's counts of model calls and tool
// runs while it ran. Only for cases that run one at a time: the counts are
// routershim's, over every gateway.
func sendCounted(t *suite, a ask) (answer, error) {
	before, err := shimStatsOf(t.ctx, false)
	if err != nil {
		return answer{}, err
	}
	ans, err := sendAsk(t, a)
	if err != nil {
		return ans, err
	}
	after, err := shimStatsOf(t.ctx, false)
	if err != nil {
		return ans, err
	}
	ans.modelCalls, ans.toolRuns = int(after.ModelCalls-before.ModelCalls), int(after.ToolRuns-before.ToolRuns)
	return ans, nil
}

func (a answer) entries(tool string) []toolEntry {
	var out []toolEntry
	for _, e := range a.tools {
		if e.Tool == tool {
			out = append(out, e)
		}
	}
	return out
}

var loopHTTP = &http.Client{Timeout: 3 * time.Minute}

// shimURL is routershim's, for its counts (GET /shim/stats).
var shimURL = env("SHIM_URL", "http://routershim:8080")

// shimStats reads routershim's counts; with reset, it also starts a new peak.
func shimStatsOf(ctx context.Context, reset bool) (shimCounts, error) {
	method := "GET"
	if reset {
		method = "POST"
	}
	var c shimCounts
	req, err := http.NewRequestWithContext(ctx, method, shimURL+"/shim/stats", nil)
	if err != nil {
		return c, err
	}
	resp, err := loopHTTP.Do(req)
	if err != nil {
		return c, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return c, fmt.Errorf("routershim stats: status %d", resp.StatusCode)
	}
	return c, json.NewDecoder(resp.Body).Decode(&c)
}

// noModel runs f and checks that routershim saw no model call meanwhile.
func noModel(ctx context.Context, f func() error) error {
	before, err := shimStatsOf(ctx, false)
	if err != nil {
		return err
	}
	if err := f(); err != nil {
		return err
	}
	after, err := shimStatsOf(ctx, false)
	if err != nil {
		return err
	}
	if n := after.ModelCalls - before.ModelCalls; n != 0 {
		return fmt.Errorf("the model was called %d times", n)
	}
	return nil
}

// refusedToModel checks that the model was given an error as a tool result,
// as mockupstream shows the results it saw.
func refusedToModel(a answer) error {
	if !strings.Contains(a.text, "[result] Error:") {
		return errors.New("the model was not told the call was refused")
	}
	return nil
}

func sendAsk(t *suite, a ask) (answer, error) {
	gw := gatewayURL
	if a.gateway != "" {
		gw = a.gateway
	}
	body := a.raw
	if body == nil {
		body = a.body()
	}
	req, err := http.NewRequestWithContext(t.ctx, "POST", gw+a.path(), bytes.NewReader(body))
	if err != nil {
		return answer{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-devmachine-loop"+a.caller) // made up: routershim replaces it
	if a.anthropic {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	start := time.Now()
	resp, err := loopHTTP.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer resp.Body.Close()
	ans := answer{status: resp.StatusCode, header: resp.Header, firstByte: time.Since(start)}
	if !a.stream || resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		ans.took = time.Since(start)
		if err != nil {
			return ans, err
		}
		if a.stream && resp.StatusCode == 200 {
			return ans, errors.New("asked to stream, got no event stream")
		}
		return ans, ans.readJSON(body, a.anthropic)
	}
	err = ans.readSSE(resp.Body, a.anthropic, start)
	ans.took = time.Since(start)
	return ans, err
}

func (ans *answer) readJSON(body []byte, anthropic bool) error {
	var r struct {
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
		Content []struct{ Type, Text string } `json:"content"`
		Tools   []toolEntry                   `json:"x_0g_tools"`
		Error   struct{ Code string }         `json:"error"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return fmt.Errorf("status %d, not JSON", ans.status)
	}
	ans.tools, ans.code = r.Tools, r.Error.Code
	if anthropic {
		for _, c := range r.Content {
			ans.text += c.Text
		}
	} else if len(r.Choices) > 0 {
		ans.text = r.Choices[0].Message.Content
	}
	return nil
}

func (ans *answer) readSSE(body io.Reader, anthropic bool, start time.Time) error {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	last := "" // the kind of the last data frame
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, ":"):
			ans.comments = append(ans.comments, strings.TrimSpace(strings.TrimPrefix(line, ":")))
			continue
		case !strings.HasPrefix(line, "data:"):
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			ans.ended, ans.toolsLast = true, last == "tools"
			break
		}
		var f struct {
			Type    string `json:"type"`
			Choices []struct {
				Delta struct{ Content string } `json:"delta"`
			} `json:"choices"`
			Delta struct{ Type, Text string } `json:"delta"`
			Tools []toolEntry                 `json:"x_0g_tools"`
			Error *struct{ Code string }      `json:"error"`
		}
		if json.Unmarshal([]byte(data), &f) != nil {
			return errors.New("a frame is not JSON")
		}
		text := ""
		switch {
		case f.Error != nil:
			ans.code, last = f.Error.Code, "error"
		case f.Tools != nil:
			ans.tools, last = f.Tools, "tools"
		case anthropic && f.Type == "message_stop":
			ans.ended, ans.toolsLast = true, last == "tools"
		case anthropic && f.Type == "content_block_delta":
			text, last = f.Delta.Text, "text"
		case !anthropic && len(f.Choices) > 0:
			text, last = f.Choices[0].Delta.Content, "text"
		default:
			last = "other"
		}
		if text != "" && ans.firstText == 0 {
			ans.firstText = time.Since(start)
		}
		ans.text += text
		if ans.ended {
			break
		}
	}
	return sc.Err()
}

// loop runs the cases of the tool loop.
func (t *suite) loop() {
	searchLine := fmt.Sprintf(`MOCKTOOL 1 web_search {"query":"%s weather"}`, t.kept)
	page := "https://example.com/" + t.kept + "/page"
	fetchLine := fmt.Sprintf(`MOCKTOOL 1 web_fetch {"url":"%s"}`, page)
	// The file name carries the marker: it must reach no log (5.5, 6).
	filename := t.personal + ".pdf"

	// expect checks what every good loop answer has.
	expect := func(a answer, stream bool, tools map[string]int) error {
		if a.status != 200 {
			return fmt.Errorf("status %d, code %q", a.status, a.code)
		}
		if a.code != "" {
			return fmt.Errorf("an error in the answer: %s", a.code)
		}
		// 5.9: a loop's answer carries no single provider's headers.
		for _, h := range []string{"X-Provider", "ZG-Res-Key"} {
			if a.header.Get(h) != "" {
				return fmt.Errorf("the answer has %s", h)
			}
		}
		if stream && (!a.ended || !a.toolsLast) {
			return fmt.Errorf("stream: ended %v, x_0g_tools just before the end %v", a.ended, a.toolsLast)
		}
		got := map[string]int{}
		for _, e := range a.tools {
			if e.Tool == "model" {
				continue
			}
			got[e.Tool]++
			// What routershim bills: 20000 micro-USD a unit (simulated).
			// Files are parsed before the first round: round 0.
			if e.Units < 1 || e.TotalCost != fmt.Sprint(20000*e.Units) || e.Currency != "usd" || e.RequestID == "" || e.Round < 0 || (e.Tool == "file-parse") != (e.Round == 0) {
				return fmt.Errorf("x_0g_tools: %+v", e)
			}
		}
		for tool, n := range tools {
			if got[tool] != n {
				return fmt.Errorf("x_0g_tools has %d %s, want %d (%v)", got[tool], tool, n, a.tools)
			}
			delete(got, tool)
		}
		if len(got) > 0 {
			return fmt.Errorf("x_0g_tools has more: %v", got)
		}
		if len(a.entries("model")) == 0 {
			return errors.New("x_0g_tools lists no model round")
		}
		return nil
	}
	// exa checks how many searches and pages reached mockexa.
	exa := func(searches, pages int, want string) error {
		reqs, err := t.c.recorded(t.ctx)
		if err != nil {
			return err
		}
		s, p := 0, 0
		for _, r := range reqs {
			if strings.Contains(r.Body, `"urls"`) {
				p++
			} else {
				s++
			}
			if want != "" && !strings.Contains(r.Body, want) {
				return errors.New("mockexa got a request without what the model asked for")
			}
		}
		if s != searches || p != pages {
			return fmt.Errorf("mockexa got %d searches and %d pages, want %d and %d", s, p, searches, pages)
		}
		return nil
	}

	for _, anthropic := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			kind := map[bool]string{false: "chat", true: "messages"}[anthropic] + map[bool]string{false: "", true: ", stream"}[stream]
			t.test("loop: a search ("+kind+")", func() error {
				t.runs++
				before, err := shimStatsOf(t.ctx, false)
				if err != nil {
					return err
				}
				a, err := sendAsk(t, ask{anthropic: anthropic, stream: stream, tools: []string{"0g:web_search"}, user: "what is the weather?\n" + searchLine})
				if err != nil {
					return err
				}
				if err := expect(a, stream, map[string]int{"web-search": 1}); err != nil {
					return err
				}
				// The control for every "no model" check: routershim counts this
				// loop's two model rounds (or more, should a round be tried again) and its one tool run.
				after, err := shimStatsOf(t.ctx, false)
				if err != nil {
					return err
				}
				if m, r := after.ModelCalls-before.ModelCalls, after.ToolRuns-before.ToolRuns; m < 2 || r != 1 {
					return fmt.Errorf("routershim counted %d model calls and %d tool runs, want 2 or more and 1", m, r)
				}
				// The model's last round shows the tool results it was given.
				if !strings.Contains(a.text, "https://example.com/1") {
					return errors.New("the answer does not show the search results")
				}
				if stream && !slices.Contains(a.comments, "0g web_search") {
					return fmt.Errorf("stream: no ': 0g web_search' comment, got %q", a.comments)
				}
				for _, c := range a.comments {
					if t.leaks(c) {
						return errors.New("a comment carries the query")
					}
				}
				return exa(1, 0, t.kept)
			})
			t.withAll("loop: a page the user gave ("+kind+")", func() error {
				t.runs++
				a, err := sendAsk(t, ask{anthropic: anthropic, stream: stream, tools: []string{"0g:web_fetch"}, user: "read " + page + "\n" + fetchLine})
				if err != nil {
					return err
				}
				if err := expect(a, stream, map[string]int{"web-fetch": 1}); err != nil {
					return err
				}
				if stream && !slices.Contains(a.comments, "0g web_fetch") {
					return fmt.Errorf("stream: no ': 0g web_fetch' comment, got %q", a.comments)
				}
				return exa(0, 1, t.kept)
			})
		}
	}
	for _, anthropic := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			kind := map[bool]string{false: "chat", true: "messages"}[anthropic] + map[bool]string{false: "", true: ", stream"}[stream]
			// The link is only in the search results: the round-2 line is in
			// the system message, as the user's links would also be allowed.
			t.withAll("loop: a page a search found ("+kind+")", func() error {
				t.runs += 2
				a, err := sendAsk(t, ask{anthropic: anthropic, stream: stream, tools: []string{"0g:web_search", "0g:web_fetch"},
					system: "MOCKTOOL 2 web_fetch {\"url\":\"https://example.com/1\"}", user: "look it up\n" + searchLine})
				if err != nil {
					return err
				}
				if err := expect(a, stream, map[string]int{"web-search": 1, "web-fetch": 1}); err != nil {
					return err
				}
				return exa(1, 1, "")
			})
		}
	}
	// 5.4: only links in the user's messages or the search results. The line
	// is in the system message, so the link is in no user message.
	t.withAll("loop: a page nobody gave: refused, not fetched", func() error {
		a, err := sendCounted(t, ask{tools: []string{"0g:web_fetch"}, system: fetchLine, user: "read the page"})
		if err != nil {
			return err
		}
		if err := expect(a, false, nil); err != nil {
			return err
		}
		if err := refusedToModel(a); err != nil {
			return err
		}
		if a.toolRuns != 0 {
			return fmt.Errorf("%d tool runs: the refused link was fetched", a.toolRuns)
		}
		return exa(0, 0, "")
	})
	// Links in earlier assistant and tool messages are not the user's.
	for _, c := range []struct {
		name    string
		history []map[string]any
		round   int // mockupstream's first round: 1 + the history's assistant turns with tool calls
	}{
		{"an assistant message", []map[string]any{
			{"role": "user", "content": "find me a page"},
			{"role": "assistant", "content": "The page to read is " + page},
		}, 1},
		{"a tool message", []map[string]any{
			{"role": "user", "content": "find me a page"},
			{"role": "assistant", "content": nil, "tool_calls": []map[string]any{{"id": "call_1", "type": "function",
				"function": map[string]any{"name": "lookup", "arguments": "{}"}}}},
			{"role": "tool", "tool_call_id": "call_1", "content": "The page to read is " + page},
		}, 2},
	} {
		t.withAll("loop: a link from "+c.name+": refused, not fetched", func() error {
			a, err := sendCounted(t, ask{tools: []string{"0g:web_fetch"}, clientTools: []string{"lookup"}, history: c.history,
				system: strings.Replace(fetchLine, "MOCKTOOL 1 ", fmt.Sprintf("MOCKTOOL %d ", c.round), 1), user: "read the page"})
			if err != nil {
				return err
			}
			if err := expect(a, false, nil); err != nil {
				return err
			}
			if err := refusedToModel(a); err != nil {
				return err
			}
			if a.toolRuns != 0 {
				return fmt.Errorf("%d tool runs: the refused link was fetched", a.toolRuns)
			}
			return exa(0, 0, "")
		})
	}
	// 5.2: web_search max_uses is 1 by default; the second is refused to the model.
	t.test("loop: a second search past max_uses: not run", func() error {
		t.runs++
		a, err := sendCounted(t, ask{tools: []string{"0g:web_search"},
			user: "search twice\n" + searchLine + "\n" + fmt.Sprintf(`MOCKTOOL 1 web_search {"query":"%s again"}`, t.kept)})
		if err != nil {
			return err
		}
		if err := expect(a, false, map[string]int{"web-search": 1}); err != nil {
			return err
		}
		if err := refusedToModel(a); err != nil {
			return err
		}
		// Refused by the gateway itself: the second search reached no router.
		if a.toolRuns != 1 {
			return fmt.Errorf("%d tool runs, want the first search's one", a.toolRuns)
		}
		return exa(1, 0, t.kept)
	})
	// The first release's setting: Web Search only (gateway-search).
	for _, stream := range []bool{false, true} {
		t.test(fmt.Sprintf("loop: a search, Web Search only (chat, stream %v)", stream), func() error {
			t.runs++
			a, err := sendAsk(t, ask{gateway: searchGatewayURL, stream: stream, tools: []string{"0g:web_search"}, user: "what is the weather?\n" + searchLine})
			if err != nil {
				return err
			}
			if err := expect(a, stream, map[string]int{"web-search": 1}); err != nil {
				return err
			}
			return exa(1, 0, t.kept)
		})
	}
	// A tool not turned on there: 501 tools_not_enabled, not to be retried; with
	// a file beside it too, the 501 comes before main's file refusal (K6, K7).
	for _, c := range []struct {
		name      string
		anthropic bool
		tool      string
		files     [][]byte
	}{
		{"chat", false, "0g:web_fetch", nil},
		{"messages", true, "0g:web_fetch", nil},
		{"chat, openrouter:web_fetch", false, "openrouter:web_fetch", nil},
		{"chat, a file beside it", false, "0g:web_fetch", [][]byte{[]byte("not a PDF " + t.personal)}},
	} {
		t.test("loop: a fetch, Web Search only: 501 tools_not_enabled ("+c.name+")", func() error {
			return noModel(t.ctx, func() error {
				a, err := sendAsk(t, ask{gateway: searchGatewayURL, anthropic: c.anthropic, tools: []string{c.tool},
					user: "read " + page + "\n" + fetchLine, files: c.files, filename: filename})
				if err != nil {
					return err
				}
				if a.status != 501 || a.code != "tools_not_enabled" || a.header.Get("X-Should-Retry") != "false" {
					return fmt.Errorf("status %d, code %q, X-Should-Retry %q", a.status, a.code, a.header.Get("X-Should-Retry"))
				}
				return exa(0, 0, "")
			})
		})
	}
	// 5.10: with file_parse off a file is handled as main handles it, even
	// beside web_search: no loop, the same refusal.
	t.test("loop: a search and a PDF, Web Search only: as main", func() error {
		f := ask{tools: []string{"0g:web_search"}, user: "read it\n" + searchLine,
			files: [][]byte{t.pdf(pdfgen.Doc{Pages: []string{t.personal + " search and file"}})}, filename: filename}
		return noModel(t.ctx, func() error {
			f.gateway = mainGatewayURL
			want, err := sendAsk(t, f)
			if err != nil {
				return err
			}
			f.gateway = searchGatewayURL
			a, err := sendAsk(t, f)
			if err != nil {
				return err
			}
			if want.status != 400 || want.code != "sealed_request_file_part" {
				return fmt.Errorf("main answered %d %q, not 400 sealed_request_file_part", want.status, want.code)
			}
			if a.status != want.status || a.code != want.code {
				return fmt.Errorf("status %d, code %q; main %d, %q", a.status, a.code, want.status, want.code)
			}
			return exa(0, 0, "")
		})
	})
	t.test("loop: a caller's function named web_search: 400 tool_name_conflict", func() error {
		a, err := sendCounted(t, ask{tools: []string{"0g:web_search"}, clientTools: []string{"web_search"}, user: searchLine})
		if err != nil {
			return err
		}
		if a.status != 400 || a.code != "tool_name_conflict" {
			return fmt.Errorf("status %d, code %q", a.status, a.code)
		}
		if a.modelCalls != 0 || a.toolRuns != 0 {
			return fmt.Errorf("%d model calls and %d tool runs before the refusal", a.modelCalls, a.toolRuns)
		}
		return exa(0, 0, "")
	})

	// Files: parsed before the first round, one file-parse call each.
	for _, anthropic := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			kind := map[bool]string{false: "chat", true: "messages"}[anthropic] + map[bool]string{false: "", true: ", stream"}[stream]
			// Each its own file: the cache is by caller and content.
			doc := t.pdf(pdfgen.Doc{Pages: []string{t.personal + " " + kind + " page 1", t.personal + " " + kind + " page 2"}})
			f := ask{anthropic: anthropic, stream: stream, user: "read it", files: [][]byte{doc}, filename: filename}
			t.withAll("loop: a PDF ("+kind+")", func() error {
				t.runs++
				a, err := sendAsk(t, f)
				if err != nil {
					return err
				}
				if err := expect(a, stream, map[string]int{"file-parse": 1}); err != nil {
					return err
				}
				if e := a.entries("file-parse"); e[0].Units != 2 {
					return fmt.Errorf("file-parse units %d, want 2", e[0].Units)
				}
				if stream && !slices.Contains(a.comments, "0g file_parse") {
					return fmt.Errorf("stream: no ': 0g file_parse' comment, got %q", a.comments)
				}
				for _, c := range a.comments {
					if t.leaks(c) {
						return errors.New("a comment carries the file name or text")
					}
				}
				return nil
			})
			// 5.5: the same caller, the same file: from the cache, not parsed or billed.
			t.withAll("loop: the same PDF again: from the cache ("+kind+")", func() error {
				f.user = "read it again"
				a, err := sendCounted(t, f)
				if err != nil {
					return err
				}
				if a.toolRuns != 0 || a.modelCalls < 1 {
					return fmt.Errorf("%d tool runs and %d model calls, want none and the model's", a.toolRuns, a.modelCalls)
				}
				return expect(a, stream, nil)
			})
		}
	}
	t.withAll("loop: three PDFs in one request: three parses, one at a time", func() error {
		t.runs += 3
		if _, err := shimStatsOf(t.ctx, true); err != nil {
			return err
		}
		a, err := sendAsk(t, ask{user: "read them", files: [][]byte{t.numbered(1), t.numbered(3), t.numbered(4)}, filename: filename})
		if err != nil {
			return err
		}
		if st, err := shimStatsOf(t.ctx, false); err != nil {
			return err
		} else if st.ToolPeak != 1 {
			return fmt.Errorf("%d file-parse calls at once, want 1", st.ToolPeak)
		}
		if err := expect(a, false, map[string]int{"file-parse": 3}); err != nil {
			return err
		}
		var units []int
		for _, e := range a.entries("file-parse") {
			units = append(units, e.Units)
		}
		if slices.Sort(units); !slices.Equal(units, []int{1, 3, 4}) {
			return fmt.Errorf("file-parse units %v, want 1, 3 and 4", units)
		}
		return nil
	})
	// 5.5: a PDF the broker has no file place for is tried again after 1 s and
	// 2 s. The broker's 8 file places are held by slow uploads straight to it,
	// for long enough (all three tries fail: 429 tool_busy, no model) or not
	// (a later try parses it).
	big := t.pdf(bigDoc(t.personal, 4, 1_200_000)) // sealed, over 1 MiB: it needs a file place
	// hold is below the broker's read deadline for the held uploads
	// (5 s + 1 s a MiB, client/slow.go allowed), which would end them first.
	busy := func(name string, hold time.Duration, check func(a answer, took time.Duration) error) {
		t.withAll(name, func() error {
			held := make(chan error, brokerFilePlaces)
			started := 0
			// Whatever ends the case, the held uploads end first: they would
			// keep the file places into the next case.
			drain := func() (err error) {
				for ; started > 0; started-- {
					err = errors.Join(err, <-held)
				}
				return err
			}
			defer drain()
			for range brokerFilePlaces {
				s, err := t.c.seal(t.c.encPub, "file-parse", fileBody("hold.pdf", bigPDF("held", 2, 1_200_000)))
				if err != nil {
					return err
				}
				t.runs++
				started++
				go func() {
					r, err := t.c.postSlowly(t.ctx, brokerURL+"/v1/proxy/tools/run", s.body,
						http.Header{"Content-Type": {"application/json"}, "Authorization": {session(listedKey)}}, hold)
					if err == nil && r.status != 200 {
						err = fmt.Errorf("a held upload: status %d", r.status)
					}
					held <- err
				}()
			}
			time.Sleep(500 * time.Millisecond) // the places are taken as the headers arrive
			start := time.Now()
			a, err := sendCounted(t, ask{user: "read it", files: [][]byte{big}, filename: filename})
			took := time.Since(start)
			if err := errors.Join(err, drain()); err != nil {
				return err
			}
			fmt.Printf("       answered %d %s after %d ms\n", a.status, a.code, took.Milliseconds())
			return check(a, took)
		})
	}
	busy("loop: a PDF while the file places stay full: 429 tool_busy after two retries", 5500*time.Millisecond, func(a answer, took time.Duration) error {
		if a.status != 429 || a.code != "tool_busy" {
			return fmt.Errorf("status %d, code %q", a.status, a.code)
		}
		if a.modelCalls != 0 {
			return fmt.Errorf("the model was called %d times", a.modelCalls)
		}
		if took < 3*time.Second || a.toolRuns != 3 {
			return fmt.Errorf("refused after %v and %d tries: not three, after waiting 1 s and 2 s", took, a.toolRuns)
		}
		return nil
	})
	busy("loop: a PDF while the file places are full for 2 s: parsed on a retry", 2*time.Second, func(a answer, took time.Duration) error {
		t.runs++
		if err := expect(a, false, map[string]int{"file-parse": 1}); err != nil {
			return err
		}
		if took < time.Second || a.toolRuns < 2 {
			return fmt.Errorf("parsed after %v and %d tries: the places were not full", took, a.toolRuns)
		}
		return nil
	})
	t.withAll("loop: a damaged PDF: 400 file_parse_failed, no model", func() error {
		t.runs++
		return noModel(t.ctx, func() error {
			a, err := sendAsk(t, ask{user: "read it", files: [][]byte{[]byte("%PDF-1.7 " + t.personal)}, filename: filename})
			if err != nil {
				return err
			}
			if a.status != 400 || a.code != "file_parse_failed" {
				return fmt.Errorf("status %d, code %q", a.status, a.code)
			}
			return nil
		})
	})
}
