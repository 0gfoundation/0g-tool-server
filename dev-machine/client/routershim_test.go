package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/0gfoundation/0g-pc-e2ee/protocol/crypto"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/wire"
)

// shimCall is a sealed tool request to a throwaway enclave key, and the
// client's key its response is sealed to: routershim checks shapes, not who can
// open them.
type shimCall struct {
	body      []byte
	clientPub crypto.PublicKey
}

func sealForShim(t *testing.T, tool string) shimCall {
	t.Helper()
	_, enc, err := crypto.GenerateRecipientKey()
	if err != nil {
		t.Fatal(err)
	}
	_, clientPub, err := crypto.GenerateRecipientKey()
	if err != nil {
		t.Fatal(err)
	}
	name, _ := json.Marshal(tool)
	env, err := wire.SealRequestFor(wire.ProfileTool, enc, wire.Request{"tool": name, "input": json.RawMessage(`{"query":"q"}`)},
		nil, "0x0000000000000000000000000000000000000001", clientPub)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return shimCall{body, clientPub}
}

// reply is a 200 the enclave could have sent for c: tool, units, and the
// fields left out of the signature.
func (c shimCall) reply(t *testing.T, tool string, units int, unbound ...string) []byte {
	t.Helper()
	name, _ := json.Marshal(tool)
	usage, _ := json.Marshal(map[string]int{"units": units})
	frame, err := wire.SealResponseFor(wire.ProfileTool, c.clientPub,
		wire.Response{"tool": name, "output": json.RawMessage(`{"results":[]}`), "usage": usage}, nil, unbound...)
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// shimRun sends body to toolRun with a broker that answers status and reply,
// and returns what toolRun answered and how many calls the broker saw.
func shimRun(t *testing.T, req *http.Request, status int, reply []byte) (*httptest.ResponseRecorder, int64) {
	t.Helper()
	var calls atomic.Int64
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer app-sk-") {
			w.WriteHeader(http.StatusTeapot) // not a status any case expects
			return
		}
		w.Header().Set("ZG-Failure-Source", "client")
		w.Header().Set("Retry-After", "3")
		w.Header().Set("ZG-Res-Key", "k")
		w.WriteHeader(status)
		_, _ = w.Write(reply)
	}))
	defer b.Close()
	old := brokerURL
	brokerURL = b.URL
	defer func() { brokerURL = old }()
	w := httptest.NewRecorder()
	var traces atomic.Int64
	toolRun(w, req, b.Client(), &traces)
	return w, calls.Load()
}

func runShim(t *testing.T, body []byte, status int, reply string) (*httptest.ResponseRecorder, int64) {
	t.Helper()
	return shimRun(t, httptest.NewRequest("POST", "/v1/tools/run", bytes.NewReader(body)), status, []byte(reply))
}

func shimError(t *testing.T, w *httptest.ResponseRecorder) (typ, code string) {
	t.Helper()
	var e struct{ Error struct{ Type, Code string } }
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return e.Error.Type, e.Error.Code
}

func TestRoutershimBrokerErrors(t *testing.T) {
	body := sealForShim(t, "web-search").body
	huge := `{"error":{"message":"` + strings.Repeat("x", 16<<20) + `","type":"x","code":"tool_busy"}}`
	for _, tc := range []struct {
		name               string
		status             int
		reply              string
		wantStatus         int
		wantType, wantCode string
	}{
		{"caller not allowed is the router's fault", 403, `{"error":{"message":"m","type":"permission_error","code":"tool_caller_not_allowed"}}`, 502, "api_error", "tool_backend_failed"},
		{"caller not allowed only on a 403", 400, `{"error":{"message":"m","type":"x","code":"tool_caller_not_allowed"}}`, 400, "invalid_request_error", "provider_error"},
		{"another 403 code", 403, `{"error":{"message":"m","type":"permission_error","code":"other"}}`, 403, "api_error", "provider_error"},
		{"a table code", 400, `{"error":{"message":"the query: secret","type":"invalid_request_error","code":"invalid_tool_input"}}`, 400, "invalid_request_error", "invalid_tool_input"},
		{"an unknown 400 code", 400, `{"error":{"message":"m","type":"x","code":"made_up"}}`, 400, "invalid_request_error", "provider_error"},
		{"an empty code is the tool format", 400, `{"error":{"message":"m","type":"x","code":""}}`, 400, "invalid_request_error", "provider_error"},
		{"a message that is not a string: no code", 429, `{"error":{"message":1,"code":"tool_busy"}}`, 429, "rate_limit_error", "provider_error"},
		{"an empty message: no code", 400, `{"error":{"message":"","code":"invalid_tool_input"}}`, 400, "invalid_request_error", "provider_error"},
		{"unknown_tool", 404, `{"error":{"message":"m","type":"x","code":"unknown_tool"}}`, 404, "invalid_request_error", "unknown_tool"},
		{"a 404 code outside the table", 404, `{"error":{"message":"m","type":"x","code":"tool_busy"}}`, 404, "invalid_request_error", "provider_error"},
		{"request_timeout", 408, `{"error":{"message":"m","type":"x","code":"request_timeout"}}`, 408, "invalid_request_error", "request_timeout"},
		{"tool_busy", 429, `{"error":{"message":"m","type":"x","code":"tool_busy"}}`, 429, "rate_limit_error", "tool_busy"},
		{"tool_backend_failed", 502, `{"error":{"message":"m","type":"x","code":"tool_backend_failed"}}`, 502, "api_error", "tool_backend_failed"},
		{"a 503 code", 503, `{"error":{"message":"m","type":"x","code":"tool_unavailable"}}`, 503, "server_error", "provider_error"},
		{"key mismatch, tool format", 409, `{"error":{"message":"e2ee_key_mismatch: x","type":"x","code":"c"}}`, 409, "invalid_request_error", "e2ee_key_mismatch"},
		{"another 409, tool format", 409, `{"error":{"message":"m","type":"x","code":"c"}}`, 409, "api_error", "provider_error"},
		{"key mismatch, old format", 409, `{"error":"e2ee_key_mismatch: x"}`, 409, "invalid_request_error", "e2ee_key_mismatch"},
		{"e2ee, old format", 400, `{"error":"e2ee: bad"}`, 400, "invalid_request_error", "encryption_required"},
		{"e2ee, old format, only on a 400", 401, `{"error":"e2ee: bad"}`, 502, "api_error", "tool_backend_failed"},
		{"old format otherwise", 401, `{"error":"no session"}`, 502, "api_error", "tool_backend_failed"},
		{"not JSON", 503, `<html>busy</html>`, 502, "api_error", "tool_backend_failed"},
		{"an error over 16 MiB", 429, huge, 502, "api_error", "tool_backend_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, calls := runShim(t, body, tc.status, tc.reply)
			if calls != 1 || w.Code != tc.wantStatus {
				t.Fatalf("status %d after %d broker calls, want %d after 1", w.Code, calls, tc.wantStatus)
			}
			if typ, code := shimError(t, w); typ != tc.wantType || code != tc.wantCode {
				t.Fatalf("type %q code %q, want %q %q", typ, code, tc.wantType, tc.wantCode)
			}
			if strings.Contains(w.Body.String(), "secret") {
				t.Fatal("the broker's message was relayed")
			}
			if w.Header().Get("ZG-Failure-Source") != "" {
				t.Fatal("ZG-Failure-Source relayed")
			}
			if w.Header().Get("Retry-After") != "3" || w.Header().Get("ZG-Res-Key") != "k" || w.Header().Get("X-Provider") != provider {
				t.Fatalf("headers %v", w.Header())
			}
		})
	}
}

func TestRoutershimRefusesBeforeTheBroker(t *testing.T) {
	sealed := sealForShim(t, "web-search").body
	// "tool" repeated: decoded, it is the same valid request, so only the
	// member count on the raw bytes refuses it.
	members := append([]byte("{"+strings.Repeat(`"tool":"web-search",`, 16384)), sealed[1:]...)
	var env map[string]json.RawMessage
	if err := json.Unmarshal(sealed, &env); err != nil {
		t.Fatal(err)
	}
	// unbound_fields freeing `tool` from the AAD: only
	// wire.CheckToolRequest sees it.
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(env["_e2ee"], &meta); err != nil {
		t.Fatal(err)
	}
	meta["unbound_fields"] = json.RawMessage(`["tool"]`)
	e2ee, _ := json.Marshal(meta)
	with := func(k, v string) []byte {
		m := map[string]json.RawMessage{}
		for key, val := range env {
			m[key] = val
		}
		if v == "" {
			delete(m, k)
		} else {
			m[k] = json.RawMessage(v)
		}
		b, _ := json.Marshal(m)
		return b
	}
	badFields := with("_e2ee", string(e2ee))
	for _, tc := range []struct {
		name       string
		body       []byte
		wantStatus int
		wantCode   string
	}{
		{"over 16384 members, repeated names counted", members, 400, "encryption_required"},
		{"not an object", []byte(`[1]`), 400, "encryption_required"},
		{"not sealed", []byte(`{"tool":"web-search","input":{}}`), 400, "encryption_required"},
		{"a cleartext input beside the envelope", with("input", `{"query":"q"}`), 400, "encryption_required"},
		{"named by model", with("model", `"web-search"`), 400, "invalid_tool_input"},
		{"no tool", with("tool", ""), 400, "invalid_tool_input"},
		{"an empty tool", with("tool", `""`), 400, "invalid_tool_input"},
		{"a tool the router does not serve", sealForShim(t, "web-other").body, 404, "unknown_tool"},
		{"an envelope CheckToolRequest refuses", badFields, 400, "encryption_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, calls := runShim(t, tc.body, 200, `{}`)
			if calls != 0 || w.Code != tc.wantStatus {
				t.Fatalf("status %d after %d broker calls, want %d after 0", w.Code, calls, tc.wantStatus)
			}
			if _, code := shimError(t, w); code != tc.wantCode {
				t.Fatalf("code %q, want %q", code, tc.wantCode)
			}
		})
	}
}

func TestRoutershimBodyCap(t *testing.T) {
	sized := func(n int) []byte {
		b := sealForShim(t, "web-search").body
		return append(b[:len(b)-1], append(bytes.Repeat([]byte(" "), n-len(b)), '}')...)
	}
	for _, tc := range []struct {
		name       string
		size       int
		declared   bool
		wantStatus int
		wantCalls  int64
	}{
		{"16 MiB declared", 16 << 20, true, 404, 1},
		{"16 MiB + 1 declared", 16<<20 + 1, true, 413, 0},
		{"16 MiB, length unknown", 16 << 20, false, 404, 1},
		{"16 MiB + 1, length unknown", 16<<20 + 1, false, 400, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/v1/tools/run", bytes.NewReader(sized(tc.size)))
			if !tc.declared {
				req.ContentLength = -1
			}
			w, calls := shimRun(t, req, 404, []byte(`{"error":{"message":"m","type":"x","code":"unknown_tool"}}`))
			if calls != tc.wantCalls || w.Code != tc.wantStatus {
				t.Fatalf("status %d after %d broker calls, want %d after %d", w.Code, calls, tc.wantStatus, tc.wantCalls)
			}
		})
	}
}

func TestRoutershimReply(t *testing.T) {
	c := sealForShim(t, "web-search")
	good := c.reply(t, "web-search", 1, "x_0g_trace")
	// "tool" repeated: the same frame decoded, only the member count refuses it.
	members := append([]byte("{"+strings.Repeat(`"tool":"web-search",`, 16384)), good[1:]...)
	over := append(good[:len(good)-1], append(bytes.Repeat([]byte(" "), 16<<20), '}')...)
	for _, tc := range []struct {
		name  string
		reply []byte
		ok    bool
	}{
		{"a good frame", good, true},
		{"over 16384 members, checked before decoding", members, false},
		{"another tool", c.reply(t, "web-fetch", 1, "x_0g_trace"), false},
		{"x_0g_trace in the signature", c.reply(t, "web-search", 1), false},
		{"units over the tool's maximum", c.reply(t, "web-search", 2, "x_0g_trace"), false},
		{"over 16 MiB", over, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, calls := shimRun(t, httptest.NewRequest("POST", "/v1/tools/run", bytes.NewReader(c.body)), 200, tc.reply)
			if calls != 1 {
				t.Fatalf("%d broker calls", calls)
			}
			if !tc.ok {
				if w.Code != 502 {
					t.Fatalf("status %d, want 502", w.Code)
				}
				if _, code := shimError(t, w); code != "invalid_sealed_response" {
					t.Fatalf("code %q", code)
				}
				return
			}
			if w.Code != 200 || w.Header().Get("X-Provider") != provider || w.Header().Get("ZG-Res-Key") != "k" || w.Header().Get("ZG-Failure-Source") != "" {
				t.Fatalf("status %d, headers %v", w.Code, w.Header())
			}
			var frame struct {
				Trace struct {
					RequestID string `json:"request_id"`
					Billing   struct {
						Currency  string `json:"currency"`
						TotalCost string `json:"total_cost"`
					} `json:"billing"`
				} `json:"x_0g_trace"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &frame); err != nil {
				t.Fatal(err)
			}
			if frame.Trace.RequestID != w.Header().Get("X-Request-ID") || frame.Trace.Billing.Currency != "usd" || frame.Trace.Billing.TotalCost != "20000" {
				t.Fatalf("trace %+v", frame.Trace)
			}
		})
	}
	// Nothing charged: no billing.
	w, _ := shimRun(t, httptest.NewRequest("POST", "/v1/tools/run", bytes.NewReader(c.body)), 200, c.reply(t, "web-search", 0, "x_0g_trace"))
	if w.Code != 200 || strings.Contains(w.Body.String(), "billing") {
		t.Fatalf("0 units: status %d, body has billing %v", w.Code, strings.Contains(w.Body.String(), "billing"))
	}
}

func TestRoutershimRetryAfterOn429(t *testing.T) {
	body := sealForShim(t, "web-search").body
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		_, _ = w.Write([]byte(`{"error":{"message":"m","type":"x","code":"tool_busy"}}`))
	}))
	defer b.Close()
	old := brokerURL
	brokerURL = b.URL
	defer func() { brokerURL = old }()
	w := httptest.NewRecorder()
	var traces atomic.Int64
	toolRun(w, httptest.NewRequest("POST", "/v1/tools/run", bytes.NewReader(body)), b.Client(), &traces)
	if w.Code != 429 || w.Header().Get("Retry-After") != "5" {
		t.Fatalf("status %d, Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
}

// shimWith runs toolRun against a broker that answers status, reply and headers.
func shimWith(t *testing.T, body []byte, status int, reply string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(reply))
	}))
	defer b.Close()
	old := brokerURL
	brokerURL = b.URL
	defer func() { brokerURL = old }()
	w := httptest.NewRecorder()
	var traces atomic.Int64
	toolRun(w, httptest.NewRequest("POST", "/v1/tools/run", bytes.NewReader(body)), b.Client(), &traces)
	return w
}

func TestRoutershimMoreMapping(t *testing.T) {
	body := sealForShim(t, "web-search").body
	for _, tc := range []struct {
		name               string
		status             int
		reply              string
		wantStatus         int
		wantType, wantCode string
	}{
		{"query_empty_after_redaction", 400, `{"error":{"message":"m","code":"query_empty_after_redaction"}}`, 400, "invalid_request_error", "query_empty_after_redaction"},
		{"unsupported_file_type", 400, `{"error":{"message":"m","code":"unsupported_file_type"}}`, 400, "invalid_request_error", "unsupported_file_type"},
		{"file_parse_failed", 400, `{"error":{"message":"m","code":"file_parse_failed"}}`, 400, "invalid_request_error", "file_parse_failed"},
		{"key mismatch text on a 400, tool format", 400, `{"error":{"message":"e2ee_key_mismatch: x","code":"c"}}`, 400, "invalid_request_error", "provider_error"},
		{"key mismatch text on a 502, old format", 502, `{"error":"e2ee_key_mismatch: x"}`, 502, "api_error", "tool_backend_failed"},
		{"old-format 409 that is no key mismatch", 409, `{"error":"conflict"}`, 502, "api_error", "tool_backend_failed"},
		{"an error object with no code: the old format", 429, `{"error":{"message":"x"}}`, 502, "api_error", "tool_backend_failed"},
		{"a top-level message: e2ee", 400, `{"message":"e2ee: bad"}`, 400, "invalid_request_error", "encryption_required"},
		{"a top-level message beside an empty error.message: no code", 409, `{"error":{"message":"","code":"c"},"message":"e2ee_key_mismatch: x"}`, 409, "invalid_request_error", "e2ee_key_mismatch"},
		{"500", 500, `{"error":{"message":"m","code":"c"}}`, 500, "server_error", "provider_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := shimWith(t, body, tc.status, tc.reply, nil)
			if w.Code != tc.wantStatus {
				t.Fatalf("status %d, want %d", w.Code, tc.wantStatus)
			}
			if typ, code := shimError(t, w); typ != tc.wantType || code != tc.wantCode {
				t.Fatalf("type %q code %q, want %q %q", typ, code, tc.wantType, tc.wantCode)
			}
			if w.Header().Get("Content-Type") != "application/json" || !strings.HasPrefix(w.Header().Get("X-Request-ID"), "shim-") {
				t.Fatalf("headers %v", w.Header())
			}
			if w.Header().Get("Retry-After") != "" {
				t.Fatal("Retry-After on an answer that is no 429")
			}
		})
	}
}

func TestRoutershimHeaders(t *testing.T) {
	body := sealForShim(t, "web-search").body
	w := shimWith(t, body, 404, `{"error":{"message":"m","code":"unknown_tool"}}`,
		map[string]string{"Cache-Control": "no-store", "X-Trace-Id": "tr", "ZG-Res-Key": "k", "X-Other": "o"})
	for k, v := range map[string]string{"Cache-Control": "no-store", "X-Trace-Id": "tr", "ZG-Res-Key": "k", "X-Provider": provider, "X-Other": ""} {
		if got := w.Header().Get(k); got != v {
			t.Errorf("%s %q, want %q", k, got, v)
		}
	}
	// Refusals before the broker carry the request ID too, and the right
	// type and code.
	for _, tc := range []struct {
		name               string
		req                *http.Request
		wantStatus         int
		wantType, wantCode string
	}{
		{"declared over the cap", func() *http.Request {
			r := httptest.NewRequest("POST", "/v1/tools/run", strings.NewReader("{}"))
			r.ContentLength = 16<<20 + 1
			return r
		}(), 413, "payload_too_large", "payload_too_large"},
		{"read over the cap", func() *http.Request {
			r := httptest.NewRequest("POST", "/v1/tools/run", bytes.NewReader(make([]byte, 16<<20+1)))
			r.ContentLength = -1
			return r
		}(), 400, "invalid_request_error", "invalid_request"},
		{"_e2ee null is not sealed", httptest.NewRequest("POST", "/v1/tools/run", strings.NewReader(`{"_e2ee":null,"tool":"nope"}`)), 400, "invalid_request_error", "encryption_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, calls := shimRun(t, tc.req, 200, []byte(`{}`))
			if calls != 0 || w.Code != tc.wantStatus || !strings.HasPrefix(w.Header().Get("X-Request-ID"), "shim-") {
				t.Fatalf("status %d after %d calls, X-Request-ID %q", w.Code, calls, w.Header().Get("X-Request-ID"))
			}
			if typ, code := shimError(t, w); typ != tc.wantType || code != tc.wantCode {
				t.Fatalf("type %q code %q, want %q %q", typ, code, tc.wantType, tc.wantCode)
			}
		})
	}
}

func TestRoutershimBrokerUnreachable(t *testing.T) {
	b := httptest.NewServer(http.NotFoundHandler())
	url := b.URL
	b.Close()
	old := brokerURL
	brokerURL = url
	defer func() { brokerURL = old }()
	w := httptest.NewRecorder()
	var traces atomic.Int64
	toolRun(w, httptest.NewRequest("POST", "/v1/tools/run", bytes.NewReader(sealForShim(t, "web-search").body)), http.DefaultClient, &traces)
	if typ, code := shimError(t, w); w.Code != 502 || typ != "api_error" || code != "provider_error" {
		t.Fatalf("status %d type %q code %q", w.Code, typ, code)
	}
}

func TestRoutershimUnitMaximums(t *testing.T) {
	for _, tc := range []struct {
		tool string
		max  int
	}{{"web-search", 1}, {"web-fetch", 1}, {"file-parse", 200}} {
		c := sealForShim(t, tc.tool)
		for units, want := range map[int]int{tc.max: 200, tc.max + 1: 502} {
			w, _ := shimRun(t, httptest.NewRequest("POST", "/v1/tools/run", bytes.NewReader(c.body)), 200, c.reply(t, tc.tool, units, "x_0g_trace"))
			if w.Code != want {
				t.Errorf("%s with %d units: status %d, want %d", tc.tool, units, w.Code, want)
			}
		}
	}
}

func TestRoutershimReplyCapWithValidJSON(t *testing.T) {
	c := sealForShim(t, "web-search")
	// Padded inside the object to exactly 16 MiB + 1 bytes: read whole (the
	// shim reads up to one byte past the cap) it would decode; the router
	// refuses it for its size alone.
	pad := func(b []byte) string {
		return string(b[:len(b)-1]) + strings.Repeat(" ", 16<<20+1-len(b)) + "}"
	}
	w, _ := shimRun(t, httptest.NewRequest("POST", "/v1/tools/run", bytes.NewReader(c.body)), 200, []byte(pad(c.reply(t, "web-search", 1, "x_0g_trace"))))
	if _, code := shimError(t, w); w.Code != 502 || code != "invalid_sealed_response" {
		t.Fatalf("200: status %d code %q", w.Code, code)
	}
	w = shimWith(t, c.body, 429, pad([]byte(`{"error":{"message":"m","code":"tool_busy"}}`)), nil)
	if _, code := shimError(t, w); w.Code != 502 || code != "tool_backend_failed" {
		t.Fatalf("429: status %d code %q", w.Code, code)
	}
}

func TestRoutershimRefusalOrder(t *testing.T) {
	for _, tc := range []struct {
		name, body string
	}{
		{"a cleartext input before an unknown tool", `{"_e2ee":{},"tool":"nope","input":{}}`},
		{"not sealed before a model member", `{"tool":"web-search","model":"x"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, calls := runShim(t, []byte(tc.body), 200, `{}`)
			if _, code := shimError(t, w); calls != 0 || w.Code != 400 || code != "encryption_required" {
				t.Fatalf("status %d code %q after %d calls", w.Code, code, calls)
			}
		})
	}
}
