package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/0gfoundation/0g-pc-e2ee/protocol/wire"
)

// routershim stands in for the router in front of the gateway, which this
// machine does not have. Tool calls go to the tool broker. A model in
// SHIM_SEALED_MODELS is served by the model broker (MODEL_BROKER_URL, provider
// MODEL_PROVIDER), a chatbot broker in front of mockupstream: its previews name
// that broker and the calls pinned to it go to its /v1/proxy, so the sealed
// chat has a real quote and signature. Everything else goes to mockupstream.
//
// Like the router (its tool route and tool handler) it refuses, without
// calling the broker: a declared body over 16 MiB with 413 payload_too_large
// (a body found longer than that while read, 400 invalid_request); then, in the
// router's order, a body with too many members (wire.CheckToolMembers, on the
// raw bytes before anything decodes them), not a JSON object, not sealed or
// with a cleartext input with 400 encryption_required; a `model` member or no
// usable `tool` with 400 invalid_tool_input; a tool the router does not serve
// with 404 unknown_tool; and a failed wire.CheckToolRequest with 400
// encryption_required. It maps the broker's answers as the router does:
//   - the old {"error":"text"} format: 409 e2ee_key_mismatch relayed with a
//     fixed text, 400 "e2ee: …" as 400 encryption_required, anything else 502
//     tool_backend_failed;
//   - the tool format ({"error":{...}} with a string code, empty or not): 409
//     whose message opens with e2ee_key_mismatch as the same fixed 409; 403
//     tool_caller_not_allowed (the router's wallet missing from the broker's
//     allowlist) as 502 tool_backend_failed; a code in the contract's table for
//     its status relayed in the router's words; any other code as
//     provider_error, its type following the status;
//   - an error it cannot read whole (over 16 MiB): 502 tool_backend_failed;
//   - a 200 it cannot read whole, failing wire.CheckToolMembers (checked
//     before it is decoded) or MatchToolResponse, or whose unbound_fields is
//     not exactly [x_0g_trace]: 502 invalid_sealed_response.
//
// On every answer of the broker's it sets X-Request-ID and X-Provider and
// passes on Cache-Control, X-Trace-Id, ZG-Res-Key and Retry-After, not
// ZG-Failure-Source, which the router reads itself.
//
// Unlike the router it does not:
//   - refuse repeated or differently cased keys (CanonicalRequestKeys, 400
//     invalid_request_key);
//   - limit large tool bodies at once (LargeBodyLimit: 2 over 1 MiB, the rest
//     429 tool_busy before they are read, and a read deadline), which the file
//     cases of a build with File Parse would meet on the real router;
//   - check a 200 as VerifyToolResponse does beyond the frame and the units:
//     no ZG-Res-Key required, no signature fetched from the broker and checked
//     against the signer acknowledged on chain (on this dev chain the signer
//     is not, and the router would withhold every tool result);
//   - refuse before dispatch for the account (423, 402, an unpriced tool's
//     503), or turn a 402 into 503;
//   - keep provider health: no failure counts, throttling, holds or other
//     providers, so a burst of 429s or a 403 never makes the only tool
//     provider unavailable (503 no_available_provider) as it can on the router;
//   - limit the caller: no rate limit (429 rate_limit_exceeded), credit limit
//     or in-flight balance (402), API key, trust mode or encrypted-transit
//     checks (401, 403);
//   - read its throttle window from config: a bare 429 gets 5 s, the router's
//     default;
//   - route by model or pin: its preview names the one tool broker for any
//     tool name (the router: 404 model_not_found, 503 no_available_provider),
//     and a tool run ignores X-0G-Provider-Address.
//
// It is only a SIMULATION of the router in the x_0g_trace it adds and in its
// error texts: a tool run's 200 is billed 20000 micro-USD a unit; while
// POST /shim/model-trace {"on":true} has turned it on, a model call's 200 gets
// a trace with a request id, the provider and a billing whose input and
// output costs differ from round to round, where the router puts it on a
// sealed answer (addModelTrace). Off, the default, model answers pass as the
// broker gave them, as the compare passes need: a trace with an id of each
// call's own would differ between main and the new gateway on every sealed
// case. What it billed is kept in a ledger, which GET /shim/stats reports,
// for the loop cases to check a loop answer's x_0g_trace against (contract
// 5.7). There is no account, balance or real
// charge behind it, and no circuit breaking or retries. On model calls it
// sets X-Provider as the router does, but none of the router's other headers.
// The model preview passes on only the request's Content-Type.
//
// POST /shim/tamper {"member","value","after"} makes it add "member":value at
// the end of the _e2ee of the next tool run's 200, before its own check (which
// refuses it, as the router's would) or after (what the gateway gets from a
// router that does not check); DELETE takes back one no run took. Only for
// cases that run one at a time.
//
// GET /shim/stats counts model calls and tool runs, with the most tool runs in
// flight at once since POST /shim/stats, and the ledger: what the loop cases
// check "no model", "one at a time" and the loop's x_0g_trace with.
// It logs no request content: only paths, statuses and timings.
func routershim(ctx context.Context, listen, mockURL string) error {
	mock, err := url.Parse(mockURL)
	if err != nil {
		return err
	}
	model := modelProvider{
		url:     env("MODEL_BROKER_URL", "http://broker-model:3080"),
		address: env("MODEL_PROVIDER", "0x90F79bf6EB2c4f870365E785982E1f101E93b906"), // hardhat's public test account 3, broker-model's provider
		sealed:  map[string]bool{},
	}
	for _, m := range strings.Split(env("SHIM_SEALED_MODELS", "mock-model"), ",") {
		if m = strings.TrimSpace(m); m != "" {
			model.sealed[m] = true
		}
	}
	var bills ledger
	toModel, err := model.proxy(&bills)
	if err != nil {
		return err
	}
	toMock := httputil.NewSingleHostReverseProxy(mock)
	// No X-Forwarded-For: each gateway's address would show up in mockupstream's
	// echo of the request headers, a difference of this stand-in, not of the gateways.
	direct := toMock.Director
	toMock.Director = func(r *http.Request) { direct(r); r.Header["X-Forwarded-For"] = nil }
	toMock.ErrorLog = log.New(io.Discard, "", 0) // its errors may name hosts, nothing more; keep the output to statuses
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	var traces atomic.Int64
	var st shimStats
	broker := &http.Client{Timeout: 10 * time.Minute} // the router's provider timeout

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/routing/preview", func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
		if err != nil || len(raw) > 1<<20 {
			http.Error(w, "read", http.StatusBadRequest)
			return
		}
		var req struct {
			ServiceType string `json:"service_type"`
			Model       string `json:"model"`
		}
		_ = json.Unmarshal(raw, &req)
		if req.ServiceType != "tool" && model.serves(req.Model, r.Header.Get("X-0G-Provider-Address")) {
			model.preview(w, r, raw, mock)
			return
		}
		if req.ServiceType == "tool" {
			writeJSON(w, http.StatusOK, map[string]any{
				"object":       "routing.preview",
				"service_type": "tool",
				"providers": []map[string]string{{
					"address": provider, "canonical_id": req.Model, "model_id": req.Model, "endpoint": brokerURL,
				}},
			})
			return
		}
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
		toMock.ServeHTTP(w, r)
	})
	mux.HandleFunc("POST /v1/tools/run", func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		status := serveToolRun(w, r, broker, &traces, &st, &bills)
		logger.Info("tool run", "status", status, "ms", time.Since(start).Milliseconds())
	})
	mux.HandleFunc("GET /shim/stats", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, st.read(&bills)) })
	mux.HandleFunc("POST /shim/stats", func(w http.ResponseWriter, r *http.Request) {
		st.toolPeak.Store(st.toolRunning.Load())
		writeJSON(w, http.StatusOK, st.read(&bills))
	})
	mux.HandleFunc("POST /shim/tamper", func(w http.ResponseWriter, r *http.Request) {
		var tm tamper
		if json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&tm) != nil || tm.Member == "" || !json.Valid([]byte(tm.Value)) {
			http.Error(w, "want {member, value (JSON), after}", http.StatusBadRequest)
			return
		}
		nextTamper.Store(&tm)
		writeJSON(w, http.StatusOK, st.read(&bills))
	})
	mux.HandleFunc("POST /shim/tool-budget", func(w http.ResponseWriter, r *http.Request) {
		var ms struct {
			Total     *int64 `json:"total"`
			Floor     *int64 `json:"floor"`
			FileFloor *int64 `json:"file_floor"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 1<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&ms) != nil || ms.Total == nil || ms.Floor == nil || ms.FileFloor == nil ||
			*ms.Total <= 0 || *ms.Floor < 0 || *ms.FileFloor < 0 {
			http.Error(w, "want {total, floor, file_floor} in ms", http.StatusBadRequest)
			return
		}
		budget.Store(&shrunkBudget{toolBudget{time.Duration(*ms.Total) * time.Millisecond, time.Duration(*ms.Floor) * time.Millisecond,
			time.Duration(*ms.FileFloor) * time.Millisecond}, time.Now().Add(budgetTTL)})
		writeJSON(w, http.StatusOK, st.read(&bills))
	})
	mux.HandleFunc("DELETE /shim/tool-budget", func(w http.ResponseWriter, r *http.Request) {
		budget.Store(nil)
		writeJSON(w, http.StatusOK, st.read(&bills))
	})
	mux.HandleFunc("POST /shim/model-trace", func(w http.ResponseWriter, r *http.Request) {
		var on struct {
			On *bool `json:"on"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&on) != nil || on.On == nil {
			http.Error(w, "want {on}", http.StatusBadRequest)
			return
		}
		bills.models.Store(*on.On)
		writeJSON(w, http.StatusOK, st.read(&bills))
	})
	mux.HandleFunc("DELETE /shim/tamper", func(w http.ResponseWriter, r *http.Request) {
		nextTamper.Store(nil)
		writeJSON(w, http.StatusOK, st.read(&bills))
	})
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pinned := strings.EqualFold(r.Header.Get("X-0G-Provider-Address"), model.address)
		// A model call: pinned to the model broker on any path, or any chat or
		// messages call.
		if p := strings.TrimSuffix(r.URL.Path, "/"); pinned || p == "/v1/chat/completions" || p == "/v1/messages" {
			st.modelCalls.Add(1)
		}
		if pinned {
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			toModel.ServeHTTP(rec, r)
			logger.Info("model call", "path", r.URL.Path, "status", rec.status, "ms", time.Since(start).Milliseconds())
			return
		}
		toMock.ServeHTTP(w, r)
	}))

	srv := &http.Server{Addr: listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); _ = srv.Close() }()
	logger.Info("routershim listening", "addr", listen, "broker", brokerURL, "mock", mockURL)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// toolRun forwards one sealed tool call to the broker, as the router does, and
// answers with what the router would. It returns the status it answered.
func toolRun(w http.ResponseWriter, r *http.Request, broker *http.Client, traces, tampered *atomic.Int64, bills *ledger) int {
	arrival, b := time.Now(), currentBudget() // StampToolArrival: before the body is read
	// The router's RequestIDMiddleware: on every answer, refusals included.
	w.Header().Set("X-Request-ID", fmt.Sprintf("shim-%d", traces.Add(1)))
	const maxBody = 16 << 20 // the router's toolBodyCap
	// BodyLimit: a declared length over the cap is 413; a body that turns out
	// longer than the cap fails the read, which RunTool answers with 400.
	if r.ContentLength > maxBody {
		writeToolErr(w, http.StatusRequestEntityTooLarge, "payload_too_large", "payload_too_large")
		return http.StatusRequestEntityTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		writeToolErr(w, http.StatusBadRequest, "invalid_request_error", "invalid_request")
		return http.StatusBadRequest
	}
	if status := refuseBeforeBroker(w, body); status != 0 {
		return status
	}
	var env wire.Request
	_ = json.Unmarshal(body, &env) // refuseBeforeBroker has decoded it
	// Less than the floor left: not sent (ErrToolBudgetSpent), the caller's
	// fault, no provider's.
	floor := b.Floor
	if tool, _ := wire.ToolName(env); tool == "file-parse" {
		floor = b.FileFloor
	}
	if time.Until(arrival.Add(b.Total)) < floor {
		writeToolErr(w, http.StatusRequestTimeout, "invalid_request_error", "request_timeout")
		return http.StatusRequestTimeout
	}
	// Not the caller's context: the router runs (and charges) a call the
	// gateway has given up on. But not past the budget: an attempt is cut at
	// arrival + total, before its headers a 502 provider_error, while its 200
	// is read a 502 invalid_sealed_response; neither is charged.
	ctx, cancel := context.WithDeadline(context.WithoutCancel(r.Context()), arrival.Add(b.Total))
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", brokerURL+"/v1/proxy/tools/run", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", session(listedKey))
	resp, err := broker.Do(req)
	if err != nil {
		// No answer from the provider: the router's generic 502.
		writeToolErr(w, http.StatusBadGateway, "api_error", "provider_error")
		return http.StatusBadGateway
	}
	defer resp.Body.Close()
	// HandleResponse: on every answer of the provider's, the router's trace
	// headers and the provider's passthrough ones.
	w.Header().Set("X-Provider", provider)
	copyHeader(w, resp.Header, "Cache-Control", "X-Trace-Id", "ZG-Res-Key", "Retry-After")
	const maxReply = 16 << 20 // the router's maxDecompressedSize
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	unreadable := err != nil || len(out) > maxReply
	if resp.StatusCode != http.StatusOK {
		// An error the router could not read whole: an ordinary failure.
		if unreadable {
			writeRelayed(w, http.StatusBadGateway, "api_error", "tool_backend_failed")
			return http.StatusBadGateway
		}
		return relayError(w, resp.StatusCode, out)
	}
	tm := nextTamper.Swap(nil)
	if tm != nil && !tm.After && !unreadable {
		if out, err = tamperBytes(out, tm); err != nil {
			unreadable = true
		}
		tampered.Add(1)
	}
	// A 200 that could not be read, or that the router's VerifyToolResponse
	// refuses (members counted on the bytes before decoding), is withheld.
	frame, err := checkReply(env, out)
	if unreadable || err != nil {
		writeToolErr(w, http.StatusBadGateway, "api_error", "invalid_sealed_response")
		return http.StatusBadGateway
	}
	var usage struct {
		Units int `json:"units"`
	}
	_ = json.Unmarshal(frame["usage"], &usage)
	trace := map[string]any{"request_id": w.Header().Get("X-Request-ID")}
	if usage.Units > 0 {
		tool, _ := wire.ToolName(env)
		cost := toolPrice(tool) * usage.Units
		trace["billing"] = map[string]string{"currency": "usd", "total_cost": strconv.Itoa(cost)}
		bills.toolBill(tool, int64(usage.Units), int64(cost))
	}
	frame["x_0g_trace"], _ = json.Marshal(trace)
	if tm != nil && tm.After {
		changed, err := appendE2EEMember(frame, tm.Member, tm.Value)
		if err != nil {
			writeToolErr(w, http.StatusBadGateway, "api_error", "invalid_sealed_response")
			return http.StatusBadGateway
		}
		frame = changed
		tampered.Add(1)
	}
	writeJSON(w, http.StatusOK, frame)
	return http.StatusOK
}

// knownTools are the tools the router serves (inference.KnownTool), and
// toolMaxUnits the most units it charges a call of each.
var (
	knownTools   = []string{"web-search", "web-fetch", "file-parse"}
	toolMaxUnits = map[string]int64{"web-search": 1, "web-fetch": 1, "file-parse": 200}
)

// refuseBeforeBroker answers, as the router's middleware and RunTool do in
// this order, a request the broker must never see, and returns its status; 0
// lets it through.
func refuseBeforeBroker(w http.ResponseWriter, body []byte) int {
	refuse := func(status int, code string) int {
		writeToolErr(w, status, "invalid_request_error", code)
		return status
	}
	// ToolMembers, on the raw bytes before anything decodes them.
	if wire.CheckToolMembers(body) != nil {
		return refuse(http.StatusBadRequest, "encryption_required")
	}
	var req wire.Request
	if json.Unmarshal(body, &req) != nil || req == nil {
		return refuse(http.StatusBadRequest, "encryption_required")
	}
	// SealedRequest: an _e2ee that is null is not sealed.
	if e2ee := req["_e2ee"]; e2ee == nil || string(e2ee) == "null" || req["input"] != nil {
		return refuse(http.StatusBadRequest, "encryption_required")
	}
	if req["model"] != nil {
		return refuse(http.StatusBadRequest, "invalid_tool_input")
	}
	tool, err := wire.ToolName(req)
	if err != nil {
		return refuse(http.StatusBadRequest, "invalid_tool_input")
	}
	if !slices.Contains(knownTools, tool) {
		return refuse(http.StatusNotFound, "unknown_tool")
	}
	if wire.CheckToolRequest(req) != nil {
		return refuse(http.StatusBadRequest, "encryption_required")
	}
	return 0
}

// checkReply is the router's check of a 200 before it charges: the members
// counted on the bytes first, then the frame decoded and matched with the
// request, and x_0g_trace the only field left out of the signature.
func checkReply(env wire.Request, out []byte) (wire.Response, error) {
	if err := wire.CheckToolMembers(out); err != nil {
		return nil, fmt.Errorf("members: %w", err)
	}
	var frame wire.Response
	if err := json.Unmarshal(out, &frame); err != nil {
		return nil, err
	}
	if err := wire.MatchToolResponse(env, frame); err != nil {
		return nil, err
	}
	// checkToolFrame: units within the tool's maximum.
	// Read by its exact key, as the router does.
	tool, _ := wire.ToolName(frame)
	var usage map[string]json.RawMessage
	var units int64
	if json.Unmarshal(frame["usage"], &usage) != nil || json.Unmarshal(usage["units"], &units) != nil ||
		units < 0 || units > toolMaxUnits[tool] {
		return nil, errors.New("units out of range")
	}
	var meta struct {
		Unbound []string `json:"unbound_fields"`
	}
	if json.Unmarshal(frame["_e2ee"], &meta) != nil || !slices.Equal(meta.Unbound, []string{"x_0g_trace"}) {
		return nil, errors.New("unbound_fields is not [x_0g_trace]")
	}
	return frame, nil
}

// relayError answers a broker's non-200 as the router's toolErrorReply does.
func relayError(w http.ResponseWriter, status int, out []byte) int {
	// The contract's shape is {"error":{...}} with a string code, empty or
	// not (the router's contractErrorBody); anything else is the broker's own
	// refusal in the old {"error":"text"} format.
	var probe struct {
		Error *struct {
			Code *string `json:"code"`
		} `json:"error"`
	}
	message := errorMessage(out)
	if json.Unmarshal(out, &probe) != nil || probe.Error == nil || probe.Error.Code == nil {
		switch {
		case status == http.StatusConflict && strings.HasPrefix(message, "e2ee_key_mismatch"):
			writeKeyMismatch(w)
			return http.StatusConflict
		case status == http.StatusBadRequest && strings.HasPrefix(message, "e2ee:"):
			writeRelayed(w, http.StatusBadRequest, "invalid_request_error", "encryption_required")
			return http.StatusBadRequest
		}
		writeRelayed(w, http.StatusBadGateway, "api_error", "tool_backend_failed")
		return http.StatusBadGateway
	}
	// The router reads the code only beside a non-empty string message
	// (providerErrorMessage); without one the code is provider_error.
	code := ""
	var inner struct {
		Error struct {
			Message any `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(out, &inner) == nil {
		if m, ok := inner.Error.Message.(string); ok && m != "" {
			code = *probe.Error.Code
		}
	}
	if status == http.StatusConflict && strings.HasPrefix(message, "e2ee_key_mismatch") {
		writeKeyMismatch(w)
		return http.StatusConflict
	}
	// The router's wallet missing from the broker's allowlist: not the caller's.
	if status == http.StatusForbidden && code == "tool_caller_not_allowed" {
		writeRelayed(w, http.StatusBadGateway, "api_error", "tool_backend_failed")
		return http.StatusBadGateway
	}
	// The router's throttle window on a 429 without Retry-After (5 s).
	if status == http.StatusTooManyRequests && w.Header().Get("Retry-After") == "" {
		w.Header().Set("Retry-After", "5")
	}
	typ, code := toolErrorFor(status, code)
	// A provider's error relayed: the router's withErrorTrace adds who answered.
	writeRelayed(w, status, typ, code)
	return status
}

// errorMessage is the router's providerErrorMessage: error as a string, or
// error.message.
func errorMessage(body []byte) string {
	var probe struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(body, &probe) != nil {
		return ""
	}
	if len(probe.Error) > 0 {
		var s string
		if json.Unmarshal(probe.Error, &s) == nil {
			return s
		}
		var obj struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(probe.Error, &obj) == nil && obj.Message != "" {
			return obj.Message
		}
	}
	return probe.Message
}

// writeKeyMismatch is the router's 409 for a broker's e2ee_key_mismatch, in
// either format: the gateway re-seals on it.
func writeKeyMismatch(w http.ResponseWriter) {
	writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]string{
		"message": "e2ee_key_mismatch: the request was sealed to a key the provider no longer uses; fetch the key again and re-seal",
		"type":    "invalid_request_error", "code": "e2ee_key_mismatch"}, "x_0g_trace": relayTrace(w)})
}

// writeRelayed is an error the router writes for a provider's answer
// (captureProviderError): withErrorTrace adds who answered.
func writeRelayed(w http.ResponseWriter, status int, typ, code string) {
	writeJSON(w, status, map[string]any{
		"error":      map[string]string{"message": "routershim: " + code, "type": typ, "code": code},
		"x_0g_trace": relayTrace(w),
	})
}

// relayTrace is the router's TraceInfo without provider_identity, which it adds
// only for a provider with an identity; routershim's tool provider has none.
// Not modelled either: the router does not send a call whose caller has
// already gone; routershim does (no case hangs up before the call).
func relayTrace(w http.ResponseWriter) map[string]string {
	return map[string]string{"request_id": w.Header().Get("X-Request-ID"), "provider": provider}
}

// toolErrors are the codes the router relays in its own words, by status (its
// toolErrors table).
var toolErrors = map[int][]string{
	http.StatusBadRequest:      {"encryption_required", "invalid_tool_input", "query_empty_after_redaction", "unsupported_file_type", "file_parse_failed"},
	http.StatusNotFound:        {"unknown_tool"},
	http.StatusRequestTimeout:  {"request_timeout"},
	http.StatusTooManyRequests: {"tool_busy"},
	http.StatusBadGateway:      {"tool_backend_failed"},
}

// toolErrorFor is the type and code the router relays for a tool-format error
// with this status and code: the code when the table has it, provider_error
// when not. The type follows the status, as the router's toolErrorReply sets it.
func toolErrorFor(status int, code string) (string, string) {
	typ := "api_error" // the router's providerErrorType for a tool: api_error below 500
	switch status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestTimeout:
		typ = "invalid_request_error"
	case http.StatusTooManyRequests:
		typ = "rate_limit_error"
	case http.StatusBadGateway:
		typ = "api_error"
	default:
		if status >= 500 {
			typ = "server_error"
		}
	}
	if !slices.Contains(toolErrors[status], code) {
		code = "provider_error"
	}
	return typ, code
}

func copyHeader(w http.ResponseWriter, h http.Header, keys ...string) {
	for _, k := range keys {
		if v := h.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
}

// toolPrice is routershim's price of a unit of tool: 20000, but 5000 for
// web-fetch (as mockupstream's mockFetchFee), so that a fee put under the
// wrong tool's name shows.
func toolPrice(tool string) int {
	if tool == "web-fetch" {
		return 5000
	}
	return 20000
}

// toolBudget is the router's time for one tool call (60ba2fba3 executor.go
// toolAttemptTimeout): total from its arrival, stamped before the body is read;
// an attempt is not sent with less than floor left (fileFloor for file-parse),
// and is cut at the end of total. POST /shim/tool-budget shrinks it for a test.
type toolBudget struct{ Total, Floor, FileFloor time.Duration }

var routerBudget = toolBudget{Total: 55 * time.Second, Floor: 25 * time.Second, FileFloor: 40 * time.Second}

// budget is a shrunk budget and when it lapses: a client killed mid-case
// cannot leave it for the runs after (compare, gwload).
var budget atomic.Pointer[shrunkBudget]

type shrunkBudget struct {
	toolBudget
	until time.Time
}

const budgetTTL = 2 * time.Minute

func currentBudget() toolBudget {
	if b := budget.Load(); b != nil && time.Now().Before(b.until) {
		return b.toolBudget
	}
	return routerBudget
}

func writeToolErr(w http.ResponseWriter, status int, typ, code string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"message": "routershim: " + code, "type": typ, "code": code}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// modelProvider is the model broker, and the models it serves.
type modelProvider struct {
	url, address string
	sealed       map[string]bool
}

// serves reports whether a preview for model, or pinned to pin, is the model
// broker's. For 0g/auto it is when mockupstream's choice is sealed, which
// preview finds out.
func (m modelProvider) serves(model, pin string) bool {
	return m.sealed[model] || model == "0g/auto" || strings.EqualFold(pin, m.address)
}

// preview asks mockupstream for the preview and, unless it chose a model that
// is not sealed, names the model broker as the one provider.
func (m modelProvider) preview(w http.ResponseWriter, r *http.Request, raw []byte, mock *url.URL) {
	req, _ := http.NewRequestWithContext(r.Context(), "POST", mock.String()+"/v1/routing/preview", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		http.Error(w, "preview", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	var out map[string]json.RawMessage
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out) != nil || out == nil {
		http.Error(w, "preview", http.StatusBadGateway)
		return
	}
	var asked struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(raw, &asked)
	var auto struct {
		Model string `json:"model"`
	}
	if asked.Model == "0g/auto" && (json.Unmarshal(out["auto"], &auto) != nil || !m.sealed[auto.Model]) && !strings.EqualFold(r.Header.Get("X-0G-Provider-Address"), m.address) {
		writeJSON(w, http.StatusOK, out) // a choice in the clear: mockupstream serves it
		return
	}
	served := asked.Model
	if auto.Model != "" {
		served = auto.Model
	}
	out["providers"], _ = json.Marshal([]map[string]string{{
		"address": m.address, "canonical_id": served, "model_id": served, "endpoint": m.url,
	}})
	writeJSON(w, http.StatusOK, out)
}

// proxy forwards a call pinned to the model broker to its /v1/proxy, as the
// router does, streaming the answer as it comes.
func (m modelProvider) proxy(bills *ledger) (*httputil.ReverseProxy, error) {
	target, err := url.Parse(m.url)
	if err != nil {
		return nil, err
	}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = "/v1/proxy" + strings.TrimPrefix(pr.In.URL.Path, "/v1")
			pr.Out.URL.RawPath = ""
			pr.Out.Header.Set("Authorization", sessionFor(listedKey, m.address))
		},
		// The router names the provider that served the call (inference/handler.go).
		// And it adds its x_0g_trace, here a simulated one (addModelTrace).
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Set("X-Provider", m.address)
			return addModelTrace(resp, bills, m.address)
		},
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
	}, nil
}

// shimStats is what GET /shim/stats answers.
type shimStats struct {
	modelCalls, toolRuns, toolRunning, toolPeak, tampered atomic.Int64
}

// lastTool is routershim's last answer to a tool run: its status and, for an
// error, its code.
type lastTool struct {
	Status int    `json:"status"`
	Code   string `json:"code,omitempty"`
}

var lastToolAnswer atomic.Pointer[lastTool]

type shimCounts struct {
	LastTool   *lastTool `json:"last_tool"`
	ModelCalls int64     `json:"model_calls"`
	ToolRuns   int64     `json:"tool_runs"`
	ToolPeak   int64     `json:"tool_peak"` // the most tool runs at once since the last POST
	Tampered   int64     `json:"tampered"`  // 200s changed as POST /shim/tamper asked
	Billed     billed    `json:"billed"`    // the simulated charges (ledger)
}

func (s *shimStats) toolStart() {
	s.toolRuns.Add(1)
	n := s.toolRunning.Add(1)
	for p := s.toolPeak.Load(); n > p && !s.toolPeak.CompareAndSwap(p, n); p = s.toolPeak.Load() {
	}
}

func (s *shimStats) read(l *ledger) shimCounts {
	return shimCounts{lastToolAnswer.Load(), s.modelCalls.Load(), s.toolRuns.Load(), s.toolPeak.Load(), s.tampered.Load(), l.read()}
}

// tamper is a change POST /shim/tamper asks of the next tool run's 200: a
// member added at the end of its _e2ee, repeating one it has. Before is the
// broker's answer as the router receives it, so routershim's own check, the
// router's, refuses it; after is the frame routershim answers with, past that
// check: what a router that does not check would hand the gateway.
type tamper struct {
	Member string `json:"member"`
	Value  string `json:"value"`
	After  bool   `json:"after"`
}

// nextTamper is armed by POST /shim/tamper and taken by the next tool run that
// gets a 200 from the broker. Only for cases that run one at a time.
var nextTamper atomic.Pointer[tamper]

// serveToolRun is POST /v1/tools/run: toolRun, counted, its answer kept for
// GET /shim/stats (last_tool).
func serveToolRun(w http.ResponseWriter, r *http.Request, broker *http.Client, traces *atomic.Int64, st *shimStats, bills *ledger) int {
	st.toolStart()
	defer st.toolRunning.Add(-1)
	rec := &codeRecorder{ResponseWriter: w}
	status := toolRun(rec, r, broker, traces, &st.tampered, bills)
	lastToolAnswer.Store(&lastTool{status, rec.code()})
	return status
}

// codeRecorder keeps the start of an answer, for its error code.
type codeRecorder struct {
	http.ResponseWriter
	head []byte
}

func (c *codeRecorder) Write(p []byte) (int, error) {
	if room := 64<<10 - len(c.head); room > 0 {
		c.head = append(c.head, p[:min(room, len(p))]...)
	}
	return c.ResponseWriter.Write(p)
}

func (c *codeRecorder) code() string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(c.head, &e)
	return e.Error.Code
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) { s.status = code; s.ResponseWriter.WriteHeader(code) }
func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// tamperBytes is the broker's 200 with tm's member added to its _e2ee.
func tamperBytes(out []byte, tm *tamper) ([]byte, error) {
	var msg map[string]json.RawMessage
	if err := json.Unmarshal(out, &msg); err != nil {
		return nil, err
	}
	changed, err := appendE2EEMember(msg, tm.Member, tm.Value)
	if err != nil {
		return nil, err
	}
	return json.Marshal(changed)
}
