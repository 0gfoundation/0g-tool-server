package shell

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/0gfoundation/0g-pc-e2ee/protocol/crypto"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/proof"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/wire"
	"github.com/0gfoundation/0g-tool-server/internal/tee"
	"github.com/0gfoundation/0g-tool-server/internal/tee/teetest"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/sha3"
)

const (
	token        = "test-token-with-at-least-32-bytes" // of staging
	mainnetToken = "mainnet-token-of-at-least-32-byte"
	// marker is in everything secret. It must not be in a log or an error.
	marker = "zqx-marker-7731"
	good   = `{"tool":"web-search","output":{"results":["` + marker + `"]},"usage":{"units":1}}`
)

var tokens = Tokens{Staging: token, Mainnet: mainnetToken}

// rig is a shell between a gateway, which the tests play, and a tool-server.
type rig struct {
	t     *testing.T
	shell *Shell
	log   *lockedBuffer
	url   string
	enc   crypto.PublicKey

	mu       sync.Mutex
	requests []*http.Request // that tool-server got, with
	bodies   []string        // their bodies
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// lockedBuffer is the log, written by many goroutines.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func newRig(t *testing.T, tool http.HandlerFunc) *rig {
	t.Helper()
	r := &rig{t: t}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/tools/run" {
			body, _ := io.ReadAll(req.Body)
			r.mu.Lock()
			r.requests, r.bodies = append(r.requests, req), append(r.bodies, string(body))
			r.mu.Unlock()
		}
		tool(w, req)
	}))
	t.Cleanup(server.Close)
	id, err := tee.New(context.Background(), teetest.Serve(t, teetest.Good()))
	if err != nil {
		t.Fatal(err)
	}
	log := &lockedBuffer{}
	r.log = log
	t.Cleanup(func() {
		if s := log.String(); strings.Contains(s, marker) || strings.Contains(s, token) || strings.Contains(s, mainnetToken) {
			t.Errorf("the log has content or the token: %s", s)
		}
	})
	if r.shell, err = New(id, tokens, server.URL, slog.New(slog.NewJSONHandler(log, nil))); err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(r.shell)
	t.Cleanup(front.Close)
	r.url = front.URL
	r.enc = encKeyOf(t, id.Quote)
	return r
}

func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); io.WriteString(w, body) }
}

// encKeyOf takes the encryption key from a quote, its only source.
func encKeyOf(t *testing.T, quote []byte) crypto.PublicKey {
	var q struct{ Quote string }
	if err := json.Unmarshal(quote, &q); err != nil {
		t.Fatal(err)
	}
	raw, err := hex.DecodeString(q.Quote)
	if err != nil {
		t.Fatal(err)
	}
	return raw[568:600]
}

// sealed is a request with what is needed to open its answer.
type sealed struct {
	env  wire.Request
	priv crypto.PrivateKey
}

type sealOptions struct {
	tool, signer string
	enc          crypto.PublicKey
	noBind       bool
	extra        map[string]string
}

func (r *rig) seal(o sealOptions) sealed {
	r.t.Helper()
	priv, pub, err := crypto.GenerateRecipientKey()
	if err != nil {
		r.t.Fatal(err)
	}
	if o.tool == "" {
		o.tool = "web-search"
	}
	if o.enc == nil {
		o.enc = r.enc
	}
	if o.signer == "" {
		o.signer = r.shell.id.Address
	}
	req := wire.Request{"tool": json.RawMessage(`"` + o.tool + `"`), "input": json.RawMessage(`{"query":"` + marker + `"}`)}
	for k, v := range o.extra {
		req[k] = json.RawMessage(v)
	}
	if !o.noBind {
		if req, err = wire.AttachResponseBind(wire.ProfileTool, req, priv); err != nil {
			r.t.Fatal(err)
		}
	}
	env, err := wire.SealRequestFor(wire.ProfileTool, o.enc, req, nil, o.signer, pub)
	if err != nil {
		r.t.Fatal(err)
	}
	return sealed{env, priv}
}

func (s sealed) body() []byte { b, _ := json.Marshal(s.env); return b }

type reply struct {
	status int
	header http.Header
	body   []byte
}

func (r *rig) do(method, path string, body io.Reader, auth ...string) reply {
	r.t.Helper()
	req, err := http.NewRequest(method, r.url+path, body)
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header["Authorization"] = auth
	resp, err := http.DefaultTransport.RoundTrip(req) // follows no redirect
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	return reply{resp.StatusCode, resp.Header, b}
}

func (r *rig) run(body []byte) reply {
	r.t.Helper()
	return r.do("POST", "/v1/tools/run", bytes.NewReader(body), "Bearer "+token)
}

func (r *rig) calls() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.bodies) }

// idle waits until no call runs, and checks that all places are free again.
func (r *rig) idle(signatures int) {
	r.t.Helper()
	p := r.shell.proofs
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		p.mu.Lock()
		reserved, kept := p.reserved, len(p.byKey)
		p.mu.Unlock()
		if reserved == 0 && len(r.shell.calls) == 0 {
			if kept != signatures {
				r.t.Errorf("%d signatures kept, want %d", kept, signatures)
			}
			return
		}
		if time.Now().After(end) {
			r.t.Fatalf("not released: %d places, %d calls", reserved, len(r.shell.calls))
		}
	}
}

func wantError(t *testing.T, name string, got reply, status int, code string) {
	t.Helper()
	var body struct {
		Error struct{ Message, Type, Code string }
	}
	if err := json.Unmarshal(got.body, &body); err != nil || got.status != status || body.Error.Code != code || body.Error.Message == "" || body.Error.Type == "" {
		t.Errorf("%s: %d %s; want %d %s", name, got.status, got.body, status, code)
	}
	if strings.Contains(string(got.body), marker) {
		t.Errorf("%s: the error has content: %s", name, got.body)
	}
	if got.header.Get("ZG-Res-Key") != "" {
		t.Errorf("%s: an error with a ZG-Res-Key", name)
	}
	busy := status == http.StatusTooManyRequests
	if (got.header.Get("Retry-After") == "1") != busy || (got.header.Get("ZG-Failure-Source") == "upstream") != busy {
		t.Errorf("%s: headers = %v", name, got.header)
	}
	if code == "e2ee_key_mismatch" && !strings.HasPrefix(body.Error.Message, "e2ee_key_mismatch") {
		t.Errorf("%s: message = %q", name, body.Error.Message)
	}
}

func recoverSigner(text string, sig []byte) (string, error) {
	if len(sig) != 65 {
		return "", errors.New("bad length")
	}
	h := sha3.NewLegacyKeccak256()
	fmt.Fprintf(h, "\x19Ethereum Signed Message:\n%d%s", len(text), text)
	pub, _, err := ecdsa.RecoverCompact(append([]byte{sig[64]}, sig[:64]...), h.Sum(nil))
	if err != nil {
		return "", err
	}
	h = sha3.NewLegacyKeccak256()
	h.Write(pub.SerializeUncompressed()[1:])
	return "0x" + hex.EncodeToString(h.Sum(nil)[12:]), nil
}

// check does what the gateway does with an answer, and returns the output.
func (r *rig) check(s sealed, got reply) json.RawMessage {
	r.t.Helper()
	key := got.header.Get("ZG-Res-Key")
	if got.status != 200 || !regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`).MatchString(key) {
		r.t.Fatalf("answer = %d %s, key %q", got.status, got.body, key)
	}
	var out wire.Response
	if err := json.Unmarshal(got.body, &out); err != nil {
		r.t.Fatal(err)
	}
	if err := wire.MatchToolResponse(s.env, out); err != nil {
		r.t.Fatal(err)
	}
	meta, err := out.E2EE()
	if err != nil || len(meta.UnboundFields) != 1 || meta.UnboundFields[0] != "x_0g_trace" {
		r.t.Errorf("unbound = %v, %v", meta.UnboundFields, err)
	}
	for _, path := range []string{"/v1/signature/" + key, "/v1/proxy/signature/" + key + "?model=web-search", "/v1/signature/" + key} {
		sig := r.do("GET", path, nil)
		var full struct {
			proof.ChatSignature
			Address string `json:"signing_address"`
			Algo    string `json:"signing_algo"`
		}
		if err := json.Unmarshal(sig.body, &full); err != nil || sig.status != 200 || full.Address != r.shell.id.Address || full.Algo != "ecdsa" {
			r.t.Fatalf("%s = %d %s", path, sig.status, sig.body)
		}
		if err := full.VerifyE2EE(s.env, out, r.shell.id.Address, recoverSigner); err != nil {
			r.t.Error(err)
		}
	}
	plain, err := wire.OpenBoundResponseFor(wire.ProfileTool, s.priv, out)
	if err != nil {
		r.t.Fatal(err)
	}
	return plain["output"]
}

func TestSignerInAnyCase(t *testing.T) {
	r := newRig(t, answer(200, good))
	s := r.seal(sealOptions{signer: "0x" + strings.ToUpper(r.shell.id.Address[2:])})
	r.check(s, r.run(s.body()))
}

func TestExchange(t *testing.T) {
	r := newRig(t, answer(200, `{"tool":"web-search","output":{"results":["`+marker+`"]},"usage":{"units":1,"note":"`+marker+`"},"debug":"`+marker+`"}`))
	s := r.seal(sealOptions{extra: map[string]string{"user": `"someone"`}})
	got := r.run(s.body())
	if out := r.check(s, got); string(out) != `{"results":["`+marker+`"]}` {
		t.Errorf("output = %s", out)
	}
	if strings.Contains(string(got.body), marker) {
		t.Errorf("content in the clear: %s", got.body)
	}
	if !strings.Contains(string(got.body), `"usage":{"units":1}`) || strings.Contains(string(got.body), "debug") {
		t.Errorf("answer = %s", got.body)
	}
	// Only the two members, with a length and without the caller's headers.
	if want := `{"tool":"web-search","input":{"query":"` + marker + `"}}`; r.bodies[0] != want {
		t.Errorf("tool-server got %s", r.bodies[0])
	}
	if req := r.requests[0]; req.ContentLength != int64(len(r.bodies[0])) || req.Header.Get("Authorization") != "" {
		t.Errorf("tool-server got length %d, headers %v", req.ContentLength, req.Header)
	}
	r.idle(1)
}

// TestSignatureAtOnce fetches each signature as soon as the answer's headers
// are there. The answer is large, so that they come before its end.
// The calls are few, because each takes much CPU with -race, and other packages
// have tests of speed.
func TestSignatureAtOnce(t *testing.T) {
	r := newRig(t, answer(200, strings.Replace(good, marker, strings.Repeat("x", 600<<10), 1)))
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 3 {
				req, _ := http.NewRequest("POST", r.url+"/v1/tools/run", bytes.NewReader(r.seal(sealOptions{}).body()))
				req.Header.Set("Authorization", "Bearer "+token)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				sig := r.do("GET", "/v1/proxy/signature/"+resp.Header.Get("ZG-Res-Key"), nil)
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode != 200 || sig.status != 200 {
					t.Errorf("call %d, signature %d", resp.StatusCode, sig.status)
				}
			}
		})
	}
	wg.Wait()
	r.idle(12)
}

func TestAuth(t *testing.T) {
	r := newRig(t, answer(200, good))
	for range maxCalls { // the token is checked before there is a place
		r.shell.calls <- struct{}{}
	}
	body := r.seal(sealOptions{}).body()
	for name, auth := range map[string][]string{
		"none": nil, "empty": {""}, "wrong": {"Bearer " + strings.Repeat("x", len(token))}, "short": {"Bearer " + token[:31]},
		"longer": {"Bearer " + token + "x"}, "bare": {token}, "basic": {"Basic " + token}, "twice": {"Bearer " + token, "Bearer " + token},
		"both": {"Bearer " + token, "Bearer " + mainnetToken}, "joined": {"Bearer " + token + mainnetToken}, "bare, mainnet": {mainnetToken},
	} {
		for _, path := range []string{"POST /v1/tools/run", "GET /v1/tools"} {
			method, path, _ := strings.Cut(path, " ")
			if got := r.do(method, path, bytes.NewReader(body), auth...); got.status != 401 || string(got.body) != `{"error":"unauthorized"}` {
				t.Errorf("%s %s: %d %s", name, path, got.status, got.body)
			}
		}
	}
	for range maxCalls {
		<-r.shell.calls
	}
	if r.calls() != 0 {
		t.Error("tool-server was called")
	}
}

func TestTokens(t *testing.T) {
	for want, c := range map[string]Tokens{
		"TOOL_TOKEN_STAGING must have at least 32 bytes":        {token[:31], mainnetToken},
		"TOOL_TOKEN_MAINNET must have at least 32 bytes":        {token, mainnetToken[:31]},
		"TOOL_TOKEN_STAGING and TOOL_TOKEN_MAINNET must differ": {token, token},
	} {
		if _, err := New(nil, c, "http://x", slog.Default()); err == nil || err.Error() != want {
			t.Errorf("New = %v, want %s", err, want)
		}
	}
}

// TestEnvironments checks that each token opens both endpoints, and that every
// line of the log that is about a call has the environment.
func TestEnvironments(t *testing.T) {
	for env, token := range map[string]string{"staging": token, "mainnet": mainnetToken} {
		t.Run(env, func(t *testing.T) {
			var tool http.HandlerFunc = answer(200, good)
			r := newRig(t, func(w http.ResponseWriter, req *http.Request) { tool(w, req) })
			call := func() reply {
				return r.do("POST", "/v1/tools/run", bytes.NewReader(r.seal(sealOptions{}).body()), "Bearer "+token)
			}
			lines := 0
			logged := func(what string) {
				t.Helper()
				all := strings.Split(strings.TrimSpace(r.log.String()), "\n")
				lines++
				if last := all[len(all)-1]; len(all) != lines || !strings.Contains(last, `"env":"`+env+`"`) || !strings.Contains(last, what) {
					t.Errorf("%s: %d lines, the last is %s", what, len(all), last)
				}
			}
			if got := call(); got.status != 200 {
				t.Errorf("call: %d %s", got.status, got.body)
			}
			logged(`"units":1`)
			if got := r.do("GET", "/v1/tools", nil, "Bearer "+token); got.status != 200 {
				t.Errorf("list: %d %s", got.status, got.body)
			}

			for range maxCalls {
				r.shell.calls <- struct{}{}
			}
			wantError(t, "busy", call(), 429, "tool_busy")
			logged("too many calls") // and nothing of the list before
			for range maxCalls {
				<-r.shell.calls
			}
			for r.shell.proofs.reserve() != nil {
			}
			wantError(t, "full", call(), 429, "tool_busy")
			logged("too many signatures")
			r.shell.proofs = newProofs()

			tool = answer(500, "")
			wantError(t, "failed", call(), 502, "tool_backend_failed")
			logged("tool_backend_failed")
			wantError(t, "unhealthy", r.do("GET", "/v1/tools", nil, "Bearer "+token), 502, "tool_backend_failed")
			logged("not healthy")

			client := r.shell.backend.client
			r.shell.backend.client = &http.Client{Transport: panics{}}
			wantError(t, "panic", call(), 502, "tool_backend_failed")
			logged("panic")
			r.shell.backend.client = client

			ctx, cancel := context.WithCancel(context.Background())
			tool = func(_ http.ResponseWriter, req *http.Request) {
				cancel()
				<-req.Context().Done()
			}
			req, _ := http.NewRequestWithContext(ctx, "POST", r.url+"/v1/tools/run", bytes.NewReader(r.seal(sealOptions{}).body()))
			req.Header.Set("Authorization", "Bearer "+token)
			if _, err := http.DefaultClient.Do(req); err == nil {
				t.Error("answered")
			}
			r.idle(0) // the line is written before the place is free
			logged("caller disconnected")
		})
	}
}

// TestAuthBeforeBody sends no body: the refusal must not wait for it.
func TestAuthBeforeBody(t *testing.T) {
	r := newRig(t, answer(200, good))
	for _, auth := range []string{"wrong", token} {
		if auth == token {
			for range maxCalls {
				r.shell.calls <- struct{}{}
			}
		}
		conn, err := net.Dial("tcp", strings.TrimPrefix(r.url, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		// The headers of net/http's answer come only after it has tried to read
		// a short body, so declare a long one: it then does not.
		fmt.Fprintf(conn, "POST /v1/tools/run HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: 1000000\r\n\r\n", auth)
		conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		line := make([]byte, 12)
		if _, err := io.ReadFull(conn, line); err != nil || (string(line) != "HTTP/1.1 401" && string(line) != "HTTP/1.1 429") {
			t.Errorf("answer = %q, %v", line, err)
		}
	}
}

func TestBadRequests(t *testing.T) {
	r := newRig(t, answer(200, good))
	_, otherKey, _ := crypto.GenerateRecipientKey()
	change := func(f func(wire.Request)) []byte { s := r.seal(sealOptions{}); f(s.env); return s.body() }
	meta := func(name, value string) []byte {
		return change(func(e wire.Request) {
			var m map[string]json.RawMessage
			json.Unmarshal(e["_e2ee"], &m)
			m[name] = json.RawMessage(value)
			e["_e2ee"], _ = json.Marshal(m)
		})
	}
	for name, c := range map[string]struct {
		body   []byte
		status int
		code   string
	}{
		"not JSON":       {[]byte(marker), 400, "encryption_required"},
		"empty":          {nil, 400, "encryption_required"},
		"array":          {[]byte(`["` + marker + `"]`), 400, "encryption_required"},
		"in the clear":   {[]byte(`{"tool":"web-search","input":{"query":"` + marker + `"}}`), 400, "encryption_required"},
		"no binding":     {r.seal(sealOptions{noBind: true}).body(), 400, "encryption_required"},
		"tampered":       {change(func(e wire.Request) { e["user"] = json.RawMessage(`"` + marker + `"`) }), 400, "encryption_required"},
		"_e2ee null":     {change(func(e wire.Request) { e["_e2ee"] = json.RawMessage("null") }), 400, "encryption_required"},
		"bad ciphertext": {meta("ciphertext", `"`+marker+`"`), 400, "encryption_required"},
		"bad key id":     {meta("key_id", `"`+marker+`"`), 400, "encryption_required"},
		"input twice":    {change(func(e wire.Request) { e["input"] = json.RawMessage(`{}`) }), 400, "encryption_required"},
		"other signer":   {r.seal(sealOptions{signer: "0x" + strings.Repeat("ab", 20)}).body(), 400, "encryption_required"},
		"no tool":        {change(func(e wire.Request) { delete(e, "tool") }), 400, "invalid_tool_input"},
		"tool null":      {change(func(e wire.Request) { e["tool"] = json.RawMessage("null") }), 400, "invalid_tool_input"},
		"tool empty":     {change(func(e wire.Request) { e["tool"] = json.RawMessage(`""`) }), 400, "invalid_tool_input"},
		"tool a number":  {change(func(e wire.Request) { e["tool"] = json.RawMessage("1") }), 400, "invalid_tool_input"},
		"model":          {r.seal(sealOptions{extra: map[string]string{"model": `"web-search"`}}).body(), 400, "invalid_tool_input"},
		"too large":      {[]byte(`{"a":"` + strings.Repeat("x", maxRequest) + `"}`), 400, "invalid_tool_input"},
		"unknown tool":   {r.seal(sealOptions{tool: marker}).body(), 404, "unknown_tool"},
		"web-fetch":      {r.seal(sealOptions{tool: "web-fetch"}).body(), 404, "unknown_tool"},
		"old key":        {r.seal(sealOptions{enc: otherKey}).body(), 409, "e2ee_key_mismatch"},
		"wrong key, right id": {func() []byte {
			s, m := r.seal(sealOptions{enc: otherKey}), map[string]json.RawMessage{}
			json.Unmarshal(s.env["_e2ee"], &m)
			m["key_id"], _ = json.Marshal(base64.RawURLEncoding.EncodeToString(r.shell.id.KeyID))
			s.env["_e2ee"], _ = json.Marshal(m)
			return s.body()
		}(), 400, "encryption_required"},
	} {
		wantError(t, name, r.run(c.body), c.status, c.code)
		// Without a length, too.
		wantError(t, name+", chunked", r.do("POST", "/v1/tools/run", io.MultiReader(bytes.NewReader(c.body)), "Bearer "+token), c.status, c.code)
	}
	if n := r.calls(); n != 0 {
		t.Errorf("tool-server was called %d times", n)
	}
	r.idle(0)
}

// TestLimits has the numbers of the contract. The other tests use the names.
func TestLimits(t *testing.T) {
	if maxCalls != 20 || minToken != 32 || maxRequest != 65536 || readRate != 1048576 || maxResult != 716800 ||
		maxErrorResult != 65536 || maxProofs != 10000 || proofTTL != 10*time.Minute || healthTimeout != 2*time.Second {
		t.Error("a limit differs from the contract")
	}
	if maxSealed != 1032192 { // 16 KiB below the gateway's limit, for the trace
		t.Errorf("maxSealed = %d", maxSealed)
	}
	if len(maxUnits) != 1 || maxUnits["web-search"] != 1 {
		t.Errorf("tools = %v", maxUnits)
	}
}

// TestManyMembers opens a body directly: one with so many members is also above
// the size limit.
func TestManyMembers(t *testing.T) {
	body := `{` + strings.Repeat(`"":0,`, 16384) + `"":0}`
	if _, e, reason := new(Shell).open([]byte(body)); e != errInvalidInput || reason != "too many members" {
		t.Errorf("open = %v, %s", e, reason)
	}
}

// TestRedirect checks that an opened query is not sent on.
func TestRedirect(t *testing.T) {
	r := newRig(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/elsewhere" {
			t.Error("the redirect was followed")
			answer(200, good)(w, req)
			return
		}
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	wantError(t, "redirect", r.run(r.seal(sealOptions{}).body()), 502, "tool_backend_failed")
}

func TestToolServerAnswers(t *testing.T) {
	failure := func(code string) string {
		return `{"error":{"message":"` + marker + `","type":"x","code":"` + code + `"}}`
	}
	result := func(units string) string {
		return `{"tool":"web-search","output":{"a":"` + marker + `"},"usage":{"units":` + units + `}}`
	}
	for name, c := range map[string]struct {
		status int
		body   string
		want   int
		code   string
	}{
		"invalid input":        {400, failure("invalid_tool_input"), 400, "invalid_tool_input"},
		"nothing left":         {400, failure("query_empty_after_redaction"), 400, "query_empty_after_redaction"},
		"busy":                 {429, failure("tool_busy"), 429, "tool_busy"},
		"its own failure":      {502, failure("tool_backend_failed"), 502, "tool_backend_failed"},
		"unknown tool there":   {404, failure("unknown_tool"), 502, "tool_backend_failed"},
		"unknown code":         {400, failure(marker), 502, "tool_backend_failed"},
		"code of another tool": {400, failure("file_parse_failed"), 502, "tool_backend_failed"},
		"code and status":      {500, failure("invalid_tool_input"), 502, "tool_backend_failed"},
		"error not JSON":       {400, marker, 502, "tool_backend_failed"},
		"error too long":       {400, strings.Repeat(" ", maxErrorResult) + failure("invalid_tool_input"), 502, "tool_backend_failed"},
		"204":                  {204, "", 502, "tool_backend_failed"},
		"not JSON":             {200, marker, 502, "tool_backend_failed"},
		"other tool":           {200, strings.Replace(good, "web-search", "web-fetch", 1), 502, "tool_backend_failed"},
		"no tool":              {200, `{"output":{},"usage":{"units":1}}`, 502, "tool_backend_failed"},
		"Tool":                 {200, strings.Replace(good, `"tool"`, `"Tool"`, 1), 502, "tool_backend_failed"},
		"no usage":             {200, `{"tool":"web-search","output":{}}`, 502, "tool_backend_failed"},
		"Units":                {200, strings.Replace(good, `"units"`, `"Units"`, 1), 502, "tool_backend_failed"},
		"units null":           {200, result("null"), 502, "tool_backend_failed"},
		"units -1":             {200, result("-1"), 502, "tool_backend_failed"},
		"units 2":              {200, result("2"), 502, "tool_backend_failed"},
		"units 0.5":            {200, result("0.5"), 502, "tool_backend_failed"},
		"units a string":       {200, result(`"1"`), 502, "tool_backend_failed"},
		"no output":            {200, `{"tool":"web-search","usage":{"units":1}}`, 502, "tool_backend_failed"},
		"output null":          {200, `{"tool":"web-search","output":null,"usage":{"units":1}}`, 502, "tool_backend_failed"},
		"output a list":        {200, `{"tool":"web-search","output":[],"usage":{"units":1}}`, 502, "tool_backend_failed"},
		"too large":            {200, good + strings.Repeat(" ", maxResult+1-len(good)), 502, "tool_backend_failed"},
		// Within the limit until its < are escaped.
		"too large sealed": {200, strings.Replace(good, marker, strings.Repeat("<", 200<<10), 1), 502, "tool_backend_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, answer(c.status, c.body))
			wantError(t, name, r.run(r.seal(sealOptions{}).body()), c.want, c.code)
			if n := r.calls(); n != 1 {
				t.Errorf("tool-server was called %d times", n)
			}
			r.idle(0)
		})
	}

	t.Run("no units", func(t *testing.T) {
		r := newRig(t, answer(200, result("0")))
		s := r.seal(sealOptions{})
		r.check(s, r.run(s.body()))
	})
	t.Run("largest", func(t *testing.T) {
		r := newRig(t, answer(200, strings.Replace(good, marker, strings.Repeat("x", maxResult-len(good)+len(marker)), 1)))
		s := r.seal(sealOptions{})
		got := r.run(s.body())
		r.check(s, got)
		if len(got.body) > 1<<20-16<<10 {
			t.Errorf("sealed: %d bytes, too many for the gateway", len(got.body))
		}
	})
}

func TestToolServerDown(t *testing.T) {
	r := newRig(t, answer(200, good))
	r.shell.backend.url = "http://127.0.0.1:1"
	wantError(t, "down", r.run(r.seal(sealOptions{}).body()), 502, "tool_backend_failed")
	wantError(t, "down", r.do("GET", "/v1/tools", nil, "Bearer "+token), 502, "tool_backend_failed")
	r.idle(0)
}

// TestToolServerGarbage has a reply that net/http quotes in its error. newRig
// checks that the log does not have it.
func TestToolServerGarbage(t *testing.T) {
	r := newRig(t, func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		io.WriteString(conn, marker+" "+marker+"\r\n\r\n")
		conn.Close()
	})
	wantError(t, "garbage", r.run(r.seal(sealOptions{}).body()), 502, "tool_backend_failed")
}

func TestToolServerTimeout(t *testing.T) {
	r := newRig(t, func(_ http.ResponseWriter, req *http.Request) { <-req.Context().Done() })
	if r.shell.backend.timeout != 50*time.Second {
		t.Errorf("timeout = %v", r.shell.backend.timeout)
	}
	r.shell.backend.timeout = 50 * time.Millisecond
	wantError(t, "slow", r.run(r.seal(sealOptions{}).body()), 502, "tool_backend_failed")
	r.idle(0)
}

// TestTransport checks the client that carries the opened queries.
func TestTransport(t *testing.T) {
	tr := newBackend("x").client.Transport.(*http.Transport)
	if tr.Proxy != nil {
		t.Error("tool-server may be called through a proxy")
	}
	if tr.MaxIdleConnsPerHost != maxCalls || tr.IdleConnTimeout <= 0 || tr.IdleConnTimeout >= time.Minute {
		t.Errorf("idle connections: %d, %v; tool-server closes them after a minute", tr.MaxIdleConnsPerHost, tr.IdleConnTimeout)
	}
}

func TestTooManyCalls(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	r := newRig(t, func(w http.ResponseWriter, req *http.Request) {
		started <- struct{}{}
		<-finish
		answer(200, good)(w, req)
	})
	var wg sync.WaitGroup
	for range 20 {
		s := r.seal(sealOptions{})
		wg.Go(func() { r.check(s, r.run(s.body())) })
	}
	for range 20 {
		<-started
	}
	wantError(t, "21st", r.run(r.seal(sealOptions{}).body()), 429, "tool_busy")
	if n := r.calls(); n != 20 {
		t.Errorf("tool-server was called %d times", n)
	}
	close(finish)
	wg.Wait()
	r.idle(20)
	go func() { <-started }()
	if got := r.run(r.seal(sealOptions{}).body()); got.status != 200 {
		t.Errorf("afterwards: %d", got.status)
	}
}

func TestSignaturesFull(t *testing.T) {
	r := newRig(t, answer(200, good))
	p := r.shell.proofs
	var clock time.Duration
	p.now = func() time.Time { return time.Unix(1000, 0).Add(clock) }
	var first string
	for range maxProofs - 1 {
		first = p.reserve().publish([]byte("{}"))
	}
	s := r.seal(sealOptions{})
	r.check(s, r.run(s.body())) // the last place
	wantError(t, "full", r.run(r.seal(sealOptions{}).body()), 429, "tool_busy")
	if n := r.calls(); n != 1 {
		t.Errorf("tool-server was called %d times: a call without a place", n)
	}
	if got := r.do("GET", "/v1/signature/"+first, nil); got.status != 200 {
		t.Error("a signature was dropped to make room")
	}

	clock = proofTTL - time.Nanosecond
	if got := r.do("GET", "/v1/signature/"+first, nil); got.status != 200 {
		t.Error("a signature did not last 10 minutes")
	}
	clock = proofTTL
	wantError(t, "expired", r.do("GET", "/v1/signature/"+first, nil), 404, "not_found")
	clock += time.Second
	s = r.seal(sealOptions{})
	r.check(s, r.run(s.body()))
	r.idle(1)
}

// TestReservedPlacesCount checks that running calls count as signatures.
func TestReservedPlacesCount(t *testing.T) {
	p := newProofs()
	var last *reservation
	for range maxProofs {
		if last = p.reserve(); last == nil {
			t.Fatal("full too early")
		}
	}
	if p.reserve() != nil {
		t.Error("more places than there are")
	}
	last.release()
	last.release() // counts once
	if p.reserve() == nil || p.reserve() != nil {
		t.Error("want exactly one place after a release")
	}
}

func TestDisconnect(t *testing.T) {
	started, canceled := make(chan struct{}), make(chan struct{})
	r := newRig(t, func(_ http.ResponseWriter, req *http.Request) {
		close(started)
		<-req.Context().Done()
		close(canceled)
	})
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", r.url+"/v1/tools/run", bytes.NewReader(r.seal(sealOptions{}).body()))
	req.Header.Set("Authorization", "Bearer "+token)
	go func() { <-started; cancel() }()
	if _, err := http.DefaultClient.Do(req); err == nil {
		t.Fatal("answered")
	}
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("tool-server's call goes on")
	}
	r.idle(0)
}

// slowBody sends a request whose last byte comes after d.
func (r *rig) slowBody(d time.Duration) reply {
	pr, pw := io.Pipe()
	body := r.seal(sealOptions{}).body()
	go func() {
		pw.Write(body[:len(body)-1])
		time.Sleep(d)
		pw.Write(body[len(body)-1:])
		pw.Close()
	}()
	return r.do("POST", "/v1/tools/run", pr, "Bearer "+token)
}

func TestSlowRequest(t *testing.T) {
	r := newRig(t, answer(200, good))
	if r.shell.readGrace != 5*time.Second {
		t.Errorf("readGrace = %v", r.shell.readGrace)
	}
	r.shell.readGrace = 300 * time.Millisecond
	wantError(t, "slow", r.slowBody(time.Second), 408, "request_timeout")
	if log := r.log.String(); !strings.Contains(log, `"code":"request_timeout"`) || strings.Contains(log, "disconnected") {
		t.Errorf("log = %s", log)
	}
	if r.calls() != 0 {
		t.Error("tool-server was called")
	}
	r.idle(0)
	if got := r.slowBody(20 * time.Millisecond); got.status != 200 {
		t.Errorf("in time: %d %s", got.status, got.body)
	}
}

// TestSlowTool lets the tool take longer than the body may: the limit of the
// body must not end the call.
func TestSlowTool(t *testing.T) {
	r := newRig(t, func(w http.ResponseWriter, req *http.Request) {
		time.Sleep(600 * time.Millisecond)
		answer(200, good)(w, req)
	})
	r.shell.readGrace = 200 * time.Millisecond
	s := r.seal(sealOptions{})
	r.check(s, r.run(s.body()))
}

func TestList(t *testing.T) {
	health := answer(200, "ok")
	r := newRig(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method+" "+req.URL.Path != "GET /healthz" {
			t.Errorf("tool-server got %s %s", req.Method, req.URL.Path)
		}
		health(w, req)
	})
	for range maxCalls { // it needs no place
		r.shell.calls <- struct{}{}
	}
	if got := r.do("GET", "/v1/tools", nil, "Bearer "+token); got.status != 200 || string(got.body) != `{"tools":[{"tool":"web-search"}]}` {
		t.Errorf("tools = %d %s", got.status, got.body)
	}
	health = answer(500, marker)
	wantError(t, "unhealthy", r.do("GET", "/v1/tools", nil, "Bearer "+token), 502, "tool_backend_failed")
	health = func(_ http.ResponseWriter, req *http.Request) { <-req.Context().Done() }
	start := time.Now()
	wantError(t, "hangs", r.do("GET", "/v1/tools", nil, "Bearer "+token), 502, "tool_backend_failed")
	if d := time.Since(start); d < time.Second || d > 4*time.Second {
		t.Errorf("waited %v, want 2s", d)
	}
}

func TestQuote(t *testing.T) {
	r := newRig(t, answer(200, good))
	for _, path := range []string{"/v1/quote?legacy=false", "/v1/quote?legacy=true", "/v1/quote"} {
		got := r.do("GET", path, nil)
		if got.status != 200 || !bytes.Equal(got.body, r.shell.id.Quote) || got.header.Get("ZG-Quote-Signature") != r.shell.id.QuoteSignature {
			t.Errorf("%s = %d %s", path, got.status, got.body)
		}
	}
}

// TestOtherPaths checks that there is no redirect and no 405. The gateway takes
// any 4xx but 404 for a signature as final.
func TestOtherPaths(t *testing.T) {
	r := newRig(t, answer(200, good))
	key := r.shell.proofs.reserve().publish([]byte("{}"))
	for _, path := range []string{
		"GET /", "GET /healthz", "GET /tools/run", "POST /tools/run", "GET /v1/tools/run", "POST /v1/tools", "GET /v1/tools/", "GET /v1//tools",
		"POST /v1/quote", "GET /v1/quote/", "GET /v1/e2ee/pubkey", "GET /v1/signature", "GET /v1/signature/", "GET /v1/signature/unknown",
		"GET /v1/signature/" + key + "/", "GET /v1/signature//" + key, "GET /v1/signature/" + swapCase(key), "POST /v1/signature/" + key,
		"GET /v1/proxy/signature/unknown", "GET /v1/signature/%2e%2e%2fquote", "GET /v1/signature/../quote",
	} {
		method, path, _ := strings.Cut(path, " ")
		wantError(t, method+" "+path, r.do(method, path, nil, "Bearer "+token), 404, "not_found")
	}
}

func swapCase(s string) string {
	return strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' {
			return c - 32
		} else if c >= 'A' && c <= 'Z' {
			return c + 32
		}
		return c
	}, s)
}

// TestPanic checks that a panic, whose value could hold content, is not logged,
// and frees what the call holds.
func TestPanic(t *testing.T) {
	r := newRig(t, answer(200, good))
	r.shell.backend.client = &http.Client{Transport: panics{}}
	wantError(t, "panic", r.run(r.seal(sealOptions{}).body()), 502, "tool_backend_failed")
	r.idle(0)
}

type panics struct{}

func (panics) RoundTrip(*http.Request) (*http.Response, error) { panic(marker) }
