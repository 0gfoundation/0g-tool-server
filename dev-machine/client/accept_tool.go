package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/0gfoundation/0g-pc-e2ee/protocol/wire"
)

// toolField runs the cases of the v2 `tool` field: what the broker and the tool
// server refuse, and the broker's tool list.
func (t *suite) toolField() {
	input := toolBody(t.kept + " weather")

	// A sealed request whose cleartext tool is changed after sealing: what a
	// router, or a broken client, could send.
	changed := func(name string, set func(wire.Request), status int, code string) {
		t.test(name, func() error {
			s, err := t.c.seal(t.c.encPub, "web-search", input)
			if err != nil {
				return err
			}
			env := maps.Clone(s.env)
			set(env)
			body, err := json.Marshal(env)
			if err != nil {
				return err
			}
			r, err := t.c.post(t.ctx, &sealed{s.tool, env, body, s.priv}, nil)
			if err != nil {
				return err
			}
			if err := t.refused(r, status, code); err != nil {
				return err
			}
			return t.backendCalls(0)
		})
	}
	raw := func(v string) func(wire.Request) {
		return func(env wire.Request) { env["tool"] = json.RawMessage(v) }
	}
	changed("broker: no tool: 400 invalid_tool_input", func(env wire.Request) { delete(env, "tool") }, 400, "invalid_tool_input")
	changed("broker: tool null: 400 invalid_tool_input", raw(`null`), 400, "invalid_tool_input")
	// As before v2: the tool named by model, with no tool. The code is the same
	// as for no tool; the message must say what is wrong (broker 4d0902cd).
	t.test("broker: model instead of tool: 400 invalid_tool_input, named by model", func() error {
		s, err := t.c.seal(t.c.encPub, "web-search", input)
		if err != nil {
			return err
		}
		env := maps.Clone(s.env)
		env["model"] = env["tool"]
		delete(env, "tool")
		body, err := json.Marshal(env)
		if err != nil {
			return err
		}
		r, err := t.c.post(t.ctx, &sealed{s.tool, env, body, s.priv}, nil)
		if err != nil {
			return err
		}
		if err := t.refused(r, 400, "invalid_tool_input"); err != nil {
			return err
		}
		var e struct{ Error struct{ Message string } }
		if json.Unmarshal(r.body, &e) != nil || !strings.Contains(e.Error.Message, "not model") {
			return fmt.Errorf("message %q, want one that says the tool is named by model", e.Error.Message)
		}
		return t.backendCalls(0)
	})
	changed("broker: tool empty: 400 invalid_tool_input", raw(`""`), 400, "invalid_tool_input")
	changed("broker: tool a number: 400 invalid_tool_input", raw(`7`), 400, "invalid_tool_input")
	// Fields the broker cannot trust are refused before anything is opened, in
	// the old error format: 400 and a text that starts with prefix.
	e2eeRefused := func(name string, set func(env wire.Request, e2ee map[string]json.RawMessage), extra func(members int) string, prefix, wantText string, within time.Duration) {
		t.test("broker: "+name+": 400 e2ee:, nothing run", func() error {
			body, err := t.c.sealedBody(input, set, extra)
			if err != nil {
				return err
			}
			start := time.Now()
			r, err := t.c.post(t.ctx, &sealed{body: body}, nil)
			if err != nil {
				return err
			}
			took := time.Since(start)
			fmt.Printf("       answered %s in %d ms (request %d bytes)\n", t.describe(r), took.Milliseconds(), len(body))
			if err := oldRefusal(r, prefix, wantText); err != nil {
				return err
			}
			if within > 0 && took > within {
				return fmt.Errorf("took %v, want under %v", took, within)
			}
			return t.backendCalls(0)
		})
	}
	unseal := func(name string, set func(env wire.Request, e2ee map[string]json.RawMessage), wantText string, within time.Duration) {
		e2eeRefused(name, set, nil, "e2ee: unseal request", wantText, within)
	}
	str := func(e2ee map[string]json.RawMessage, k string) string {
		var v string
		_ = json.Unmarshal(e2ee[k], &v)
		return v
	}
	setStr := func(e2ee map[string]json.RawMessage, k, v string) { e2ee[k], _ = json.Marshal(v) }
	unseal("Tool besides tool", func(env wire.Request, _ map[string]json.RawMessage) {
		env["Tool"] = json.RawMessage(`"web-search"`)
	}, "case variant", 0)
	unseal("_e2ee with Signer_addr besides signer_addr", func(_ wire.Request, e2ee map[string]json.RawMessage) {
		e2ee["Signer_addr"] = e2ee["signer_addr"]
	}, "case variant", 0)
	unseal("signer_addr with 0X", func(_ wire.Request, e2ee map[string]json.RawMessage) {
		setStr(e2ee, "signer_addr", "0X"+strings.TrimPrefix(str(e2ee, "signer_addr"), "0x"))
	}, "signer_addr", 0)
	// key_id and client_eph_pub are read before opening, each with its own text.
	e2eeRefused("key_id not base64url", func(_ wire.Request, e2ee map[string]json.RawMessage) {
		setStr(e2ee, "key_id", "!!!!!!!!!!!")
	}, nil, "e2ee: sealed request key_id is not a key id (8 bytes, base64url)", "", 0)
	e2eeRefused("key_id of 9 bytes", func(_ wire.Request, e2ee map[string]json.RawMessage) {
		setStr(e2ee, "key_id", base64.RawURLEncoding.EncodeToString(make([]byte, 9)))
	}, nil, "e2ee: sealed request key_id is not a key id (8 bytes, base64url)", "", 0)
	e2eeRefused("client_eph_pub not base64url", func(_ wire.Request, e2ee map[string]json.RawMessage) {
		setStr(e2ee, "client_eph_pub", "not base64url!")
	}, nil, "e2ee: sealed request has invalid client_eph_pub: ", "", 0)
	e2eeRefused("client_eph_pub of 31 bytes", func(_ wire.Request, e2ee map[string]json.RawMessage) {
		setStr(e2ee, "client_eph_pub", base64.RawURLEncoding.EncodeToString(make([]byte, 31)))
	}, nil, "e2ee: sealed request client_eph_pub must be 32 bytes (X25519), got 31", "", 0)
	// All zeros is a low-order point: no shared secret comes of it.
	e2eeRefused("client_eph_pub all zeros", func(_ wire.Request, e2ee map[string]json.RawMessage) {
		setStr(e2ee, "client_eph_pub", base64.RawURLEncoding.EncodeToString(make([]byte, 32)))
	}, nil, "e2ee: sealed request client_eph_pub is not a usable X25519 key: ", "", 0)
	// Top-level members are counted before anything is decoded (contract 3.1),
	// repeated names too: at most 16384. Exactly that many is not refused for
	// its count but, being past 16 KiB, by the size; one more is refused for
	// the count.
	upTo := func(total int) func(int) string { return func(n int) string { return fillers(total - n) } }
	e2eeRefused("16384 top-level members", nil, upTo(16384),
		"e2ee: unseal request: tool request carries ", "bytes outside its ciphertext; at most 16384 are allowed", 0)
	e2eeRefused("16385 top-level members", nil, upTo(16385),
		"e2ee: sealed tool request has more than 16384 top-level members; at most 16 KiB is allowed outside its ciphertext", "", 0)
	e2eeRefused("16385 top-level members, one name repeated", nil, func(n int) string { return strings.Repeat(`,"k0":0`, 16385-n) },
		"e2ee: sealed tool request has more than 16384 top-level members; at most 16 KiB is allowed outside its ciphertext", "", 0)
	// More than 16 KiB of cleartext beside the ciphertext: a wide object of
	// about 650 KB. pad is bound into the AAD, so a broker without the cap would
	// refuse it too, after seconds of JCS: the size must be what it names, and
	// the answer must be quick (the client's time includes the upload).
	unseal("a 650 KB wide object beside the ciphertext", func(env wire.Request, _ map[string]json.RawMessage) {
		var b strings.Builder
		b.WriteByte('{')
		for i := 0; b.Len() < 650_000; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `"k%06d":0`, i)
		}
		b.WriteByte('}')
		env["pad"] = json.RawMessage(b.String())
	}, "outside its ciphertext", time.Second)
	// The request's tool is inside the AAD: sent to another tool, it cannot be opened.
	unseal("tool changed in transit", func(env wire.Request, _ map[string]json.RawMessage) {
		env["tool"] = json.RawMessage(`"web-fetch"`)
	}, "", 0)
	// Go reads JSON keys regardless of case: a key that differs only in case
	// must not slip past the checks on the exact one.
	unseal("_e2ee with Unbound_fields", func(_ wire.Request, e2ee map[string]json.RawMessage) {
		e2ee["Unbound_fields"] = json.RawMessage(`["tool"]`)
	}, "case variant", 0)
	// An _e2ee that repeats a member, whatever its values, is refused before
	// anything is opened (protocol 53065b1, §7.8): a decoder that keeps what
	// the first occurrence left could read another value than the AAD does. A
	// broker on an earlier protocol opens the request with the repeated
	// ciphertext (and runs it), and refuses the others for another reason.
	for _, c := range []struct {
		name    string
		members [][2]string
	}{
		{"unbound_fields, the second [null]", [][2]string{{"unbound_fields", `[]`}, {"unbound_fields", `[null]`}}},
		{"ciphertext, the second null", [][2]string{{"ciphertext", `null`}}},
		{"sealed_fields, the second [null]", [][2]string{{"sealed_fields", `[null]`}}},
	} {
		t.test("broker: _e2ee repeats "+c.name+": 400 e2ee:, nothing run", func() error {
			s, err := t.c.seal(t.c.encPub, "web-search", input)
			if err != nil {
				return err
			}
			env := map[string]json.RawMessage(s.env)
			for _, m := range c.members {
				if env, err = appendE2EEMember(env, m[0], m[1]); err != nil {
					return err
				}
			}
			body, err := json.Marshal(env)
			if err != nil {
				return err
			}
			r, err := t.c.post(t.ctx, &sealed{body: body}, nil)
			if err != nil {
				return err
			}
			if err := oldRefusal(r, "e2ee: unseal request", "more than once"); err != nil {
				return err
			}
			return t.backendCalls(0)
		})
	}
	// A router that adds model in the clear: the request has no unbound fields,
	// so it no longer opens; it must not be read as a tool input with a model.
	unseal("model added in the clear", func(env wire.Request, _ map[string]json.RawMessage) {
		env["model"] = json.RawMessage(`"web-search"`)
	}, "", 0)
	// Not an object is not an envelope either: refused as a request in the clear,
	// even past the count of members. (The broker's invalid_tool_input for an
	// opened request that is not an object cannot be reached: an opened request
	// always is one.)
	for _, c := range []struct{ name, body string }{
		{"[]", `[]`}, {`"web-search"`, `"web-search"`}, {"7", `7`},
		{"an array of 16400 with _e2ee", `[{"_e2ee":{}}` + strings.Repeat(`,0`, 16400) + `]`},
		{"an object of 16400 members with _e2ee, not closed", `{"_e2ee":{}` + fillers(16400)},
	} {
		body := c.body
		t.test("broker: a body that is not an object ("+c.name+"): 400 encryption_required", func() error {
			status, header, got, err := t.c.do(t.ctx, "POST", brokerURL+"/v1/proxy/tools/run", []byte(body),
				http.Header{"Content-Type": {"application/json"}, "Authorization": {session(listedKey)}})
			if err != nil {
				return err
			}
			if err := t.refused(&reply{status, header, got}, 400, "encryption_required"); err != nil {
				return err
			}
			return t.backendCalls(0)
		})
	}
	t.test("broker: a request with model: 400 invalid_tool_input", func() error {
		name, _ := json.Marshal("web-search")
		s, err := t.c.sealRequest(t.c.encPub, "web-search", wire.Request{"tool": name, "model": name, "input": json.RawMessage(input)})
		if err != nil {
			return err
		}
		r, err := t.c.post(t.ctx, s, nil)
		if err != nil {
			return err
		}
		if err := t.refused(r, 400, "invalid_tool_input"); err != nil {
			return err
		}
		return t.backendCalls(0)
	})

	// Straight to tool-server, which refuses the same requests the same way.
	for _, c := range []struct{ name, body string }{
		{"model instead of tool", `{"model":"web-search","input":` + input + `}`},
		{"model besides tool", `{"tool":"web-search","model":"web-search","input":` + input + `}`},
		{"no tool", `{"input":` + input + `}`},
		{"tool null", `{"tool":null,"input":` + input + `}`},
		{"tool empty", `{"tool":"","input":` + input + `}`},
		{"tool a number", `{"tool":7,"input":` + input + `}`},
	} {
		t.direct("tool-server: "+c.name+": 400 invalid_tool_input", c.body, 400, "invalid_tool_input")
	}
	t.direct("tool-server: a tool it does not have: 404 unknown_tool", `{"tool":"image-generation","input":`+input+`}`, 404, "unknown_tool")

	t.test("broker: GET /v1/tools lists the three tools; /v1/models none", func() error {
		status, _, body, err := t.c.do(t.ctx, "GET", brokerURL+"/v1/tools", nil, nil)
		if err != nil || status != 200 {
			return fmt.Errorf("/v1/tools: status %d, %v", status, err)
		}
		var list struct {
			Object string                       `json:"object"`
			Data   []map[string]json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(body, &list); err != nil || list.Object != "list" {
			return fmt.Errorf("/v1/tools is not a list: %.200s", body)
		}
		want := map[string]string{
			"web-search": `{"id":"web-search","object":"tool","name":"Web Search","max_units":1,"verifiability":"TeeML","tee_attested":ACK,"owned_by":"0G Foundation"}`,
			"web-fetch":  `{"id":"web-fetch","object":"tool","name":"Web Fetch","max_units":1,"verifiability":"TeeML","tee_attested":ACK,"owned_by":"0G Foundation"}`,
			"file-parse": `{"id":"file-parse","object":"tool","name":"File Parse","max_units":200,"verifiability":"TeeML","tee_attested":ACK,"owned_by":"0G Foundation"}`,
		}
		// tee_attested is the chain's acknowledgement of the TEE signer, which this
		// stack never gives: false here, the same for every tool.
		for id, w := range want {
			want[id] = strings.Replace(w, "ACK", "false", 1)
		}
		var got []string
		for _, item := range list.Data {
			var id string
			_ = json.Unmarshal(item["id"], &id)
			got = append(got, id)
			var w map[string]json.RawMessage
			if json.Unmarshal([]byte(want[id]), &w) != nil {
				return fmt.Errorf("unexpected tool %q", id)
			}
			// Exactly these fields: no price, nothing else.
			if !slices.Equal(slices.Sorted(maps.Keys(item)), slices.Sorted(maps.Keys(w))) {
				return fmt.Errorf("%s has fields %v, want %v", id, slices.Sorted(maps.Keys(item)), slices.Sorted(maps.Keys(w)))
			}
			for k, v := range w {
				if !jsonEqual(item[k], v) {
					return fmt.Errorf("%s: %s = %s, want %s", id, k, item[k], v)
				}
			}
		}
		if slices.Sort(got); !slices.Equal(got, []string{"file-parse", "web-fetch", "web-search"}) {
			return fmt.Errorf("/v1/tools lists %v", got)
		}
		status, _, body, err = t.c.do(t.ctx, "GET", brokerURL+"/v1/models", nil, nil)
		if err != nil || status != 200 {
			return fmt.Errorf("/v1/models: status %d, %v", status, err)
		}
		var models struct {
			Data []json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(body, &models); err != nil || models.Data == nil || len(models.Data) != 0 {
			return fmt.Errorf("/v1/models: want an empty data list, got %.200s", body)
		}
		return nil
	})
}

// direct posts a request in the clear straight to tool-server and checks its refusal.
func (t *suite) direct(name, body string, status int, code string) {
	t.test(name, func() error {
		t.runs++ // tool-server logs every request it answers
		st, header, got, err := t.c.do(t.ctx, "POST", toolURL+"/tools/run", []byte(body), http.Header{"Content-Type": {"application/json"}})
		if err != nil {
			return err
		}
		if err := t.refused(&reply{st, header, got}, status, code); err != nil {
			return err
		}
		return t.backendCalls(0)
	})
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// sealedBody seals a search of input, lets set change the envelope and its
// _e2ee (set may be nil), and appends what extra returns (",name":value
// members; extra gets the envelope's own count of members, and may be nil) to
// the object as raw bytes, so that the client need not build them in a map.
func (c *client) sealedBody(input string, set func(env wire.Request, e2ee map[string]json.RawMessage), extra func(members int) string) ([]byte, error) {
	s, err := c.seal(c.encPub, "web-search", input)
	if err != nil {
		return nil, err
	}
	env := maps.Clone(s.env)
	if set != nil {
		var e2ee map[string]json.RawMessage
		if err := json.Unmarshal(s.env["_e2ee"], &e2ee); err != nil {
			return nil, err
		}
		set(env, e2ee)
		env["_e2ee"], _ = json.Marshal(e2ee)
	}
	body, err := json.Marshal(env)
	if err != nil || extra == nil {
		return body, err
	}
	return append(append(body[:len(body)-1:len(body)-1], extra(len(env))...), '}'), nil
}

// fillers is n members ,"k<i>":0, each name once.
func fillers(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, `,"k%d":0`, i)
	}
	return b.String()
}

// oldRefusal checks a refusal in the broker's old format: 400, a text that
// starts with prefix and holds wantText, and no ZG-Res-Key.
func oldRefusal(r *reply, prefix, wantText string) error {
	var old struct {
		Error string `json:"error"`
	}
	if r.status != 400 || json.Unmarshal(r.body, &old) != nil || r.header.Get("ZG-Res-Key") != "" {
		return fmt.Errorf("status %d, want 400 in the old format", r.status)
	}
	if !strings.HasPrefix(old.Error, prefix) {
		return fmt.Errorf("the refusal %.200q does not start with %q", old.Error, prefix)
	}
	if !strings.Contains(old.Error, wantText) {
		return fmt.Errorf("the refusal %.200q does not say %q", old.Error, wantText)
	}
	return nil
}
