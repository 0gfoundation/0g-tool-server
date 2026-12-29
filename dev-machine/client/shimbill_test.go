package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func traced(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("%q: %v", raw, err)
	}
	tr, _ := m["x_0g_trace"].(map[string]any)
	return tr
}

func modelResp(path, ctype, body string) *http.Response {
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {ctype}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    &http.Request{URL: &url.URL{Path: path}},
	}
}

// tracing is a ledger with the model traces on.
func tracing() *ledger {
	l := new(ledger)
	l.models.Store(true)
	return l
}

func TestAddModelTraceWhole(t *testing.T) {
	l := tracing()
	resp := modelResp("/v1/proxy/chat/completions", "application/json", `{"id":"x","_e2ee":{"a":1}}  `)
	if err := addModelTrace(resp, l, "0xP"); err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(resp.Body)
	if !strings.HasPrefix(string(out), `{"id":"x","_e2ee":{"a":1},"x_0g_trace":`) {
		t.Fatalf("the rest of the answer changed: %s", out)
	}
	tr := traced(t, string(out))
	b, _ := tr["billing"].(map[string]any)
	if tr["request_id"] != "shim-m-1" || tr["provider"] != "0xP" || b["input_cost"] != "3001" || b["output_cost"] != "7010" || b["total_cost"] != "10011" || b["currency"] != "usd" {
		t.Fatalf("trace %v", tr)
	}
	if resp.ContentLength != int64(len(out)) {
		t.Fatalf("length %d, body %d", resp.ContentLength, len(out))
	}
	got := l.read()
	if got.ModelRounds != 1 || got.ModelInputCost != 3001 || got.ModelOutputCost != 7010 || got.ModelTotalCost != 10011 || got.LastModelRequestID != "shim-m-1" || got.LastModelProvider != "0xP" || !got.ModelTraces {
		t.Fatalf("ledger %+v", got)
	}
}

func TestAddModelTraceNotOn(t *testing.T) {
	for _, c := range []struct {
		name string
		resp *http.Response
		off  bool
	}{
		{"traces off", modelResp("/v1/proxy/chat/completions", "application/json", `{"id":"x"}`), true},
		{"traces off, a stream", modelResp("/v1/proxy/chat/completions", "text/event-stream", "data: {\"choices\":[],\"_e2ee\":{\"final\":true}}\n\ndata: [DONE]\n\n"), true},
		{"an error", &http.Response{StatusCode: 400, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{}}`))}, false},
		{"not an object", modelResp("/v1/proxy/chat/completions", "application/json", `[1]`), false},
		{"not JSON", modelResp("/v1/proxy/chat/completions", "application/json", `{"a":`), false},
		{"a trace already", modelResp("/v1/proxy/chat/completions", "application/json", `{"x_0g_trace":{}}`), false},
	} {
		l := tracing()
		l.models.Store(!c.off)
		before, _ := io.ReadAll(c.resp.Body)
		c.resp.Body = io.NopCloser(strings.NewReader(string(before)))
		if err := addModelTrace(c.resp, l, "0xP"); err != nil {
			t.Fatal(c.name, err)
		}
		after, _ := io.ReadAll(c.resp.Body)
		if string(after) != string(before) || l.read().ModelRounds != 0 {
			t.Fatalf("%s: %s, %d billed", c.name, after, l.read().ModelRounds)
		}
	}
}

func TestAddModelTraceStream(t *testing.T) {
	// The router traces the broker's final frame, not the usage chunk.
	chat := "data: {\"choices\":[{\"delta\":{}}],\"_e2ee\":{\"final\":false}}\n\n" +
		"data: {\"choices\":[],\"usage\":{\"total_tokens\":3},\"_e2ee\":{}}\n\n" +
		": a comment\n\n" +
		"data: {\"choices\":[],\"_e2ee\":{\"final\":true}}\n\n" +
		"data: [DONE]\n\n"
	messages := "event: message_start\ndata: {\"type\":\"message_start\",\"usage\":{\"input_tokens\":1}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":2}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	for _, c := range []struct {
		path, body string
		traced     int // the line traced
	}{
		{"/v1/proxy/chat/completions", chat, 6},
		{"/v1/proxy/messages", messages, 4},
	} {
		l := tracing()
		resp := modelResp(c.path, "text/event-stream", c.body)
		if err := addModelTrace(resp, l, "0xP"); err != nil {
			t.Fatal(err)
		}
		out, _ := io.ReadAll(resp.Body)
		lines, want := strings.Split(string(out), "\n"), strings.Split(c.body, "\n")
		if len(lines) != len(want) {
			t.Fatalf("%s: %d lines, want %d:\n%s", c.path, len(lines), len(want), out)
		}
		for i := range lines {
			if i == c.traced {
				if tr := traced(t, strings.TrimPrefix(lines[i], "data: ")); tr["request_id"] != "shim-m-1" {
					t.Fatalf("%s: line %d %q", c.path, i, lines[i])
				}
				continue
			}
			if lines[i] != want[i] {
				t.Fatalf("%s: line %d %q, want %q", c.path, i, lines[i], want[i])
			}
		}
		if l.read().ModelRounds != 1 {
			t.Fatalf("%s: %d rounds billed", c.path, l.read().ModelRounds)
		}
	}
}

func TestLedgerSince(t *testing.T) {
	var l ledger
	l.modelBill("0xP")
	l.toolBill("web-search", 1, 20000)
	before := l.read()
	l.modelBill("0xP")
	l.toolBill("web-search", 1, 20000)
	l.toolBill("file-parse", 3, 60000)
	d := l.read().since(before)
	if d.ModelRounds != 1 || d.ModelInputCost != 3002 || d.ModelOutputCost != 7020 || d.ModelTotalCost != 10022 || d.LastModelRequestID != "shim-m-2" {
		t.Fatalf("model %+v", d)
	}
	if d.ToolCalls["web-search"] != 1 || d.ToolCost["web-search"] != 20000 || d.ToolCalls["file-parse"] != 1 || d.ToolUnits["file-parse"] != 3 || d.ToolCost["file-parse"] != 60000 {
		t.Fatalf("tools %+v", d)
	}
}

func TestBilledAsTraced(t *testing.T) {
	good := func() loopAnswer {
		var tr loopTrace
		_ = json.Unmarshal([]byte(`{"request_id":"shim-m-2","provider":"0xP","billing":{"input_cost":"26003","output_cost":"14030","total_cost":"40033","web_search_cost":"20000","currency":"usd"}}`), &tr)
		return loopAnswer{trace: &tr, billed: billed{
			ModelRounds: 2, ModelInputCost: 6003, ModelOutputCost: 14030, ModelTotalCost: 20033,
			ToolCalls: map[string]int64{"web-search": 1}, ToolCost: map[string]int64{"web-search": 20000},
			LastModelRequestID: "shim-m-2", LastModelProvider: "0xP",
		}}
	}
	if err := billedAsTraced(good(), map[string]int{"web-search": 1}); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]func(*loopAnswer){
		"x_0g_tools":       func(a *loopAnswer) { a.listed = true },
		"no trace":         func(a *loopAnswer) { a.trace = nil },
		"no billing":       func(a *loopAnswer) { a.trace.Billing = nil },
		"another round's":  func(a *loopAnswer) { a.trace.RequestID = "shim-m-1" },
		"no provider":      func(a *loopAnswer) { a.trace.Provider = "" },
		"another provider": func(a *loopAnswer) { a.trace.Provider = "0xQ" },
		"no search fee":    func(a *loopAnswer) { a.trace.Billing.WebSearchCost = "" },
		"fee not in input": func(a *loopAnswer) { a.trace.Billing.InputCost = "6003" },
		"fee not in total": func(a *loopAnswer) { a.trace.Billing.TotalCost = "20033" },
		"a round left out": func(a *loopAnswer) { a.trace.Billing.OutputCost = "7020" },
		"another currency": func(a *loopAnswer) { a.trace.Billing.Currency = "0g" },
		"another tool":     func(a *loopAnswer) { a.billed.ToolCalls["web-fetch"] = 1 },
		"no model billed":  func(a *loopAnswer) { a.billed.ModelRounds = 0 },
		"two searches":     func(a *loopAnswer) { a.billed.ToolCalls["web-search"] = 2 },
	} {
		a := good()
		bad(&a)
		if billedAsTraced(a, map[string]int{"web-search": 1}) == nil {
			t.Errorf("%s: passed", name)
		}
	}
}

func TestAddModelTraceOverCap(t *testing.T) {
	big := `{"a":"` + strings.Repeat("x", 64<<20) + `"}`
	if err := addModelTrace(modelResp("/v1/proxy/chat/completions", "application/json", big), tracing(), "0xP"); err == nil {
		t.Fatal("an answer over the cap was passed on")
	}
}
