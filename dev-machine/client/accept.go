package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/0gfoundation/0g-pc-e2ee/client/sig"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/crypto"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/wire"
)

// recorded is one request as mockexa got it.
type recorded struct {
	Header http.Header `json:"header"`
	Body   string      `json:"body"`
}

func (c *client) mock(ctx context.Context, path string) error {
	status, _, _, err := c.do(ctx, "POST", mockURL+path, nil, nil)
	if err != nil || status != 204 {
		return fmt.Errorf("mockexa %s: status %d, %v", path, status, err)
	}
	return nil
}

func (c *client) recorded(ctx context.Context) ([]recorded, error) {
	status, _, body, err := c.do(ctx, "GET", mockURL+"/mock/requests", nil, nil)
	if err != nil || status != 200 {
		return nil, fmt.Errorf("mockexa requests: status %d, %v", status, err)
	}
	var out []recorded
	return out, json.Unmarshal(body, &out)
}

// suite runs the acceptance cases. The marker names the run: marker+"q" is in
// every query and link and is meant to reach mockexa; marker+"p" is in
// everything personal and must not. ctl.sh scan then looks for the marker in
// logs, files and MySQL.
type suite struct {
	c                      *client
	ctx                    context.Context
	marker, kept, personal string
	failed                 int
	notCovered             int // cases this build cannot run (skip)
	// runs is how many calls the broker should have passed on to the tool
	// server; ctl.sh compares it with the tool server's log.
	runs int
}

func (c *client) newSuite(ctx context.Context) (*suite, error) {
	marker, err := newMarker()
	return &suite{c: c, ctx: ctx, marker: marker, kept: marker + "q", personal: marker + "p"}, err
}

func (t *suite) leaks(s string) bool { return strings.Contains(strings.ToLower(s), t.marker) }

// describe is a reply's status and error, for the output: never content.
func (t *suite) describe(r *reply) string {
	body := string(r.body)
	if t.leaks(body) {
		body = "(body withheld)"
	} else if len(body) > 120 {
		body = body[:120] + "…"
	}
	return fmt.Sprintf("%d %s", r.status, body)
}

func (t *suite) test(name string, f func() error) {
	start := time.Now()
	err := t.c.mock(t.ctx, "/mock/reset")
	if err == nil {
		err = f()
	}
	verdict := "PASS"
	if err != nil {
		t.failed++
		verdict = "FAIL"
	}
	fmt.Printf("%s  %-62s %6dms\n", verdict, name, time.Since(start).Milliseconds())
	if err != nil {
		msg := err.Error()
		if t.leaks(msg) {
			msg = "(message withheld: it carries content)"
		}
		fmt.Println("      ", msg)
	}
}

// skip reports a case this build cannot run: neither a pass nor a failure.
func (t *suite) skip(name, why string) {
	t.notCovered++
	fmt.Printf("SKIP  %-62s %s\n", name, why)
}

// done resets mockexa and sums up.
func (t *suite) done() error {
	if err := t.c.mock(t.ctx, "/mock/reset"); err != nil {
		return err
	}
	if err := record("tool-runs", fmt.Sprint(t.runs)); err != nil {
		return err
	}
	if t.notCovered > 0 {
		fmt.Printf("%d cases not covered (SKIP)\n", t.notCovered)
	}
	if t.failed > 0 {
		return fmt.Errorf("%d cases failed", t.failed)
	}
	if t.notCovered > 0 {
		fmt.Println("all cases run passed")
	} else {
		fmt.Println("all cases passed")
	}
	return nil
}

// send seals one call that should reach the tool server, and posts it.
func (t *suite) send(tool, input string, extra http.Header) (*sealed, *reply, error) {
	s, err := t.c.seal(t.c.encPub, tool, input)
	if err != nil {
		return nil, nil, err
	}
	t.runs++
	r, err := t.c.post(t.ctx, s, extra)
	return s, r, err
}

// call is send for a call that must succeed: verified and opened.
func (t *suite) call(tool, input string, extra http.Header) (*sealed, *reply, *result, error) {
	s, r, err := t.send(tool, input, extra)
	if err != nil {
		return nil, nil, nil, err
	}
	if t.leaks(string(r.body)) || t.leaks(fmt.Sprint(r.header)) {
		return nil, nil, nil, errors.New("content came back in the clear")
	}
	res, err := t.c.check(t.ctx, s, r)
	return s, r, res, err
}

func (t *suite) search(input string, extra http.Header) (*sealed, *reply, *result, error) {
	return t.call("web-search", input, extra)
}

// refused checks the error format of the tool server README.
func (t *suite) refused(r *reply, status int, code string) error {
	var e struct {
		Error struct{ Message, Type, Code string } `json:"error"`
	}
	if json.Unmarshal(r.body, &e) != nil {
		return fmt.Errorf("status %d, and the body is not the error format", r.status)
	}
	typ := "invalid_request_error"
	switch status {
	case 403:
		typ = "permission_error"
	case 429:
		typ = "rate_limit_error"
	case 502:
		typ = "api_error"
	}
	switch {
	case r.status != status || e.Error.Code != code || e.Error.Type != typ || e.Error.Message == "":
		return fmt.Errorf("got %d %s %s, want %d %s %s", r.status, e.Error.Type, e.Error.Code, status, typ, code)
	case t.leaks(string(r.body)) || t.leaks(fmt.Sprint(r.header)):
		return errors.New("the error carries content")
	case r.header.Get("ZG-Res-Key") != "":
		return errors.New("the error has a ZG-Res-Key")
	}
	return nil
}

// backendCalls checks how many requests reached mockexa.
func (t *suite) backendCalls(want int) error {
	got, err := t.c.recorded(t.ctx)
	if err == nil && len(got) != want {
		err = fmt.Errorf("mockexa got %d requests, want %d", len(got), want)
	}
	return err
}

// clientHeaders say who is calling, and must not get past the broker.
func (t *suite) clientHeaders() http.Header {
	return http.Header{
		"X-Client-Test": {t.personal}, "Cookie": {"a=" + t.personal}, "X-Forwarded-For": {"203.0.113.7"},
		"User-Agent": {"agent-" + t.personal}, "Referer": {"https://" + t.personal + ".example"},
	}
}

// ownHeaders checks that mockexa got the tool server's headers and no others.
func (t *suite) ownHeaders(got recorded) error {
	allowed := []string{"Accept", "Accept-Encoding", "Content-Length", "Content-Type", "User-Agent", "X-Api-Key"}
	for name, v := range got.Header {
		if !slices.Contains(allowed, name) {
			return fmt.Errorf("mockexa got a header it should not: %s", name)
		}
		if t.leaks(strings.Join(v, " ")) {
			return fmt.Errorf("header %s carries a client value", name)
		}
	}
	return nil
}

// fails is a case that must be refused after the given number of requests to
// mockexa in the given mode.
func (t *suite) fails(name, mode, tool, input string, status int, code string, calls int) {
	t.test(name, func() error {
		if err := t.c.mock(t.ctx, "/mock/mode?mode="+mode); err != nil {
			return err
		}
		_, r, err := t.send(tool, input, nil)
		if err != nil {
			return err
		}
		if code == "unknown_tool" {
			t.runs-- // the broker answers this itself
		}
		if err := t.refused(r, status, code); err != nil {
			return err
		}
		return t.backendCalls(calls)
	})
}

// protocol runs what holds for every tool.
func (t *suite) protocol(tool, input string) {
	t.test(tool+": changing tool or units breaks signature and opening", func() error {
		s, _, res, err := t.call(tool, input, nil)
		if err != nil {
			return err
		}
		for _, ch := range []struct {
			field, value string
			allowed      bool
		}{
			{"tool", `"other-tool"`, false},
			{"tool", `"web-search-2"`, false},
			{"usage", `{"units":0}`, false},
			{"usage", `{"units":201}`, false},
			{"x_0g_trace", `{"request_id":"r"}`, true}, // the router's to add
		} {
			frame := wire.Response{}
			for k, v := range res.frame {
				frame[k] = v
			}
			frame[ch.field] = json.RawMessage(ch.value)
			sigOK := res.sig.VerifyE2EE(s.env, frame, t.c.signer, sig.Recover) == nil
			_, err := t.c.open(s, frame)
			if sigOK != ch.allowed || (err == nil) != ch.allowed {
				return fmt.Errorf("%s = %s: signature ok %t, opened %t, want %t", ch.field, ch.value, sigOK, err == nil, ch.allowed)
			}
		}
		return nil
	})

	t.test(tool+": a request in the clear is refused on every route", func() error {
		for _, path := range []string{"/tools/run", "/v1/tools/run", "/chat/completions"} {
			status, header, body, err := t.c.do(t.ctx, "POST", brokerURL+"/v1/proxy"+path, []byte(`{"tool":"`+tool+`","input":`+input+`}`),
				http.Header{"Content-Type": {"application/json"}, "Authorization": {session(listedKey)}})
			if err != nil {
				return err
			}
			if err := t.refused(&reply{status, header, body}, 400, "encryption_required"); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		}
		return t.backendCalls(0)
	})
}

// accept runs every case of every tool.
func (c *client) accept(ctx context.Context) error {
	t, err := c.newSuite(ctx)
	if err != nil {
		return err
	}
	t.toolField()
	t.webSearch()
	t.walletSecrets()
	t.webFetch()
	t.fileParse()
	t.scans()
	return t.done()
}

func (t *suite) webSearch() {
	input := toolBody(t.kept + " weather")
	t.protocol("web-search", input)

	t.test("sealed search: opened, signature verified, 1 unit", func() error {
		_, _, res, err := t.search(input, nil)
		if err != nil {
			return err
		}
		if res.units != 1 || len(res.out.Results) != 2 || !strings.Contains(res.out.SentQuery, t.kept) {
			return fmt.Errorf("units=%d results=%d", res.units, len(res.out.Results))
		}
		return t.backendCalls(1)
	})

	redacted := func(query string) error {
		secrets := []string{t.personal, "13800138000", "415", "555", "2671", "4111", "1111", "192.168", "77.13", "example.com"}
		_, _, res, err := t.search(toolBody(query), t.clientHeaders())
		if err != nil {
			return err
		}
		types := map[string]int{}
		for _, r := range res.out.Redactions {
			types[r.Type] = r.Count
		}
		fmt.Printf("       reported redactions: %v\n", types)
		for typ, want := range map[string]int{"email": 1, "secret": 2, "phone": 2, "bank_card": 1, "private_ip": 1} {
			if types[typ] != want {
				return fmt.Errorf("%d %s among the redactions, want %d", types[typ], typ, want)
			}
		}
		got, err := t.c.recorded(t.ctx)
		if err != nil || len(got) != 1 {
			return fmt.Errorf("mockexa got %d searches, %v", len(got), err)
		}
		var body struct {
			Query    string `json:"query"`
			Contents struct {
				Highlights struct {
					Query string `json:"query"`
				} `json:"highlights"`
			} `json:"contents"`
		}
		if json.Unmarshal([]byte(got[0].Body), &body) != nil {
			return errors.New("mockexa got no JSON")
		}
		if q := body.Query; q == "" || q != body.Contents.Highlights.Query || q != res.out.SentQuery || !strings.Contains(q, t.kept) {
			return errors.New("query, contents.highlights.query and sent_query are not the same text")
		}
		for i, s := range secrets {
			if strings.Contains(strings.ToLower(got[0].Body), strings.ToLower(s)) {
				return fmt.Errorf("personal item %d reached mockexa", i)
			}
		}
		return t.ownHeaders(got[0])
	}
	words := t.kept + " weather " + t.personal + "@example.com api_key=" + t.personal + "K9x2Lm 密码是：" + t.personal + "Zz9 "
	t.test("both queries sent to Exa are redacted, no client headers", func() error {
		return redacted(words + "tel 13800138000 call (415) 555-2671 card 4111 1111 1111 1111 host 192.168.77.13")
	})
	// With nothing between them, a rule can take digits from its neighbour.
	t.test("the same with the numbers next to each other", func() error {
		return redacted(words + "13800138000 (415) 555-2671 4111 1111 1111 1111 192.168.77.13")
	})

	t.test("sealed to another key, or without a session: refused", func() error {
		_, other, err := crypto.GenerateRecipientKey()
		if err != nil {
			return err
		}
		for name, to := range map[string]crypto.PublicKey{"another key": other, "no session": t.c.encPub} {
			s, err := t.c.seal(to, "web-search", input)
			if err != nil {
				return err
			}
			var h http.Header
			if name == "no session" {
				h = http.Header{"Authorization": nil}
			}
			r, err := t.c.post(t.ctx, s, h)
			if err != nil {
				return err
			}
			// The broker's own refusals, in its older {"error":"<text>"} format.
			want := map[string]struct {
				status int
				text   string
			}{"another key": {409, "e2ee_key_mismatch"}, "no session": {400, "validate session"}}[name]
			if r.status != want.status || !strings.Contains(string(r.body), want.text) || t.leaks(string(r.body)) {
				return fmt.Errorf("%s: %s, want %d %s", name, t.describe(r), want.status, want.text)
			}
		}
		return t.backendCalls(0)
	})

	// A tool service serves only the whitelist (contract 8). The account has no
	// funds either: a broker that looked it up before the whitelist would answer
	// 400 get account from contract. ctl.sh checks that it left no row.
	t.test("an account outside the whitelist: 403 tool_caller_not_allowed", func() error {
		s, err := t.c.seal(t.c.encPub, "web-search", input)
		if err != nil {
			return err
		}
		r, err := t.c.post(t.ctx, s, http.Header{"Authorization": {session(otherKey)}})
		if err != nil {
			return err
		}
		if err := t.refused(r, 403, "tool_caller_not_allowed"); err != nil {
			return err
		}
		if src := r.header.Get("ZG-Failure-Source"); src != "client" {
			return fmt.Errorf("ZG-Failure-Source %q, want client", src)
		}
		return t.backendCalls(0)
	})

	t.test("no results: 200, 0 units, results is []", func() error {
		if err := t.c.mock(t.ctx, "/mock/mode?mode=empty"); err != nil {
			return err
		}
		_, _, res, err := t.search(input, nil)
		if err != nil {
			return err
		}
		if res.units != 0 || !strings.Contains(string(res.opened["output"]), `"results":[]`) || !strings.Contains(string(res.opened["output"]), `"redactions":[]`) {
			return fmt.Errorf("units=%d results=%d", res.units, len(res.out.Results))
		}
		return nil
	})

	const tool = "web-search"
	t.fails("Exa keeps answering 429: 502 after 1 + 2 retries", "429", tool, input, 502, "tool_backend_failed", 3)
	t.fails("Exa answers 500: 502 tool_backend_failed", "500", tool, input, 502, "tool_backend_failed", 1)
	t.fails("Exa refuses the content: 400 invalid_tool_input", "prohibited", tool, input, 400, "invalid_tool_input", 1)
	t.fails("Exa does not answer: 502 tool_backend_failed", "timeout", tool, input, 502, "tool_backend_failed", 1)
	t.fails("empty query: 400 invalid_tool_input", "ok", tool, `{"query":" "}`, 400, "invalid_tool_input", 0)
	t.fails("no query: 400 invalid_tool_input", "ok", tool, `{"other":"`+t.kept+`"}`, 400, "invalid_tool_input", 0)
	t.fails("only personal data: 400 query_empty_after_redaction", "ok", tool, toolBody(t.personal+"@example.com"), 400, "query_empty_after_redaction", 0)
	t.fails("a tool the broker does not offer: 404 unknown_tool", "ok", "image-generation", input, 404, "unknown_tool", 0)

	t.test("one 429, then a result: 200 after a retry", func() error {
		if err := t.c.mock(t.ctx, "/mock/mode?mode=429&times=1"); err != nil {
			return err
		}
		_, _, res, err := t.search(input, nil)
		if err != nil {
			return err
		}
		if res.units != 1 {
			return fmt.Errorf("units=%d", res.units)
		}
		return t.backendCalls(2)
	})
}

// newMarker makes a random word and records it for ctl.sh scan, so that a scan
// cannot look for anything but what was really sent.
func newMarker() (string, error) {
	marker := "zqm"
	for range 13 {
		marker += string(rune('a' + rand.IntN(26)))
	}
	return marker, record("markers", marker)
}

// record appends a line to a file that ctl.sh scan reads.
func record(name, line string) error {
	f, err := os.OpenFile(filepath.Join(reportsDir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, line)
	return errors.Join(err, f.Close())
}
