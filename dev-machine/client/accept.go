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

// accept runs every case. The marker names the run: marker+"q" is in every
// query and is meant to reach mockexa; marker+"p" is in everything personal and
// must not. ctl.sh scan then looks for the marker in logs and MySQL.
func (c *client) accept(ctx context.Context) error {
	marker, err := newMarker()
	if err != nil {
		return err
	}
	kept, personal := marker+"q", marker+"p"
	leaks := func(s string) bool { return strings.Contains(strings.ToLower(s), marker) }
	// describe is a reply's status and error, for the output: never content.
	describe := func(r *reply) string {
		body := string(r.body)
		if leaks(body) {
			body = "(body withheld)"
		} else if len(body) > 120 {
			body = body[:120] + "…"
		}
		return fmt.Sprintf("%d %s", r.status, body)
	}
	input := toolBody(kept + " weather")

	failed := 0
	test := func(name string, f func() error) {
		start := time.Now()
		err := c.mock(ctx, "/mock/reset")
		if err == nil {
			err = f()
		}
		verdict := "PASS"
		if err != nil {
			failed++
			verdict = "FAIL"
		}
		fmt.Printf("%s  %-58s %6dms\n", verdict, name, time.Since(start).Milliseconds())
		if err != nil {
			msg := err.Error()
			if leaks(msg) {
				msg = "(message withheld: it carries content)"
			}
			fmt.Println("      ", msg)
		}
	}
	search := func(input string, extra http.Header) (*sealed, *reply, *result, error) {
		s, err := c.seal(c.encPub, "web-search", input)
		if err != nil {
			return nil, nil, nil, err
		}
		r, err := c.post(ctx, s, extra)
		if err != nil {
			return nil, nil, nil, err
		}
		if leaks(string(r.body)) || leaks(fmt.Sprint(r.header)) {
			return nil, nil, nil, errors.New("content came back in the clear")
		}
		res, err := c.check(ctx, s, r)
		return s, r, res, err
	}
	// refused checks the error format of the tool server README.
	refused := func(r *reply, status int, code string) error {
		var e struct {
			Error struct{ Message, Type, Code string } `json:"error"`
		}
		if json.Unmarshal(r.body, &e) != nil {
			return fmt.Errorf("status %d, and the body is not the error format", r.status)
		}
		typ := "invalid_request_error"
		if status == 502 {
			typ = "api_error"
		}
		switch {
		case r.status != status || e.Error.Code != code || e.Error.Type != typ || e.Error.Message == "":
			return fmt.Errorf("got %d %s %s, want %d %s %s", r.status, e.Error.Type, e.Error.Code, status, typ, code)
		case leaks(string(r.body)) || leaks(fmt.Sprint(r.header)):
			return errors.New("the error carries content")
		case r.header.Get("ZG-Res-Key") != "":
			return errors.New("the error has a ZG-Res-Key")
		}
		return nil
	}
	searches := func(want int) error {
		got, err := c.recorded(ctx)
		if err == nil && len(got) != want {
			err = fmt.Errorf("mockexa got %d searches, want %d", len(got), want)
		}
		return err
	}

	test("sealed search: opened, signature verified, 1 unit", func() error {
		_, _, res, err := search(input, nil)
		if err != nil {
			return err
		}
		if res.units != 1 || len(res.out.Results) != 2 || !strings.Contains(res.out.SentQuery, kept) {
			return fmt.Errorf("units=%d results=%d", res.units, len(res.out.Results))
		}
		return searches(1)
	})

	test("changing model or usage.units breaks signature and opening", func() error {
		s, _, res, err := search(input, nil)
		if err != nil {
			return err
		}
		for _, ch := range []struct {
			field, value string
			allowed      bool
		}{
			{"model", `"other-tool"`, false},
			{"usage", `{"units":0}`, false},
			{"usage", `{"units":2}`, false},
			{"x_0g_trace", `{"request_id":"r"}`, true}, // the router's to add
		} {
			frame := wire.Response{}
			for k, v := range res.frame {
				frame[k] = v
			}
			frame[ch.field] = json.RawMessage(ch.value)
			sigOK := res.sig.VerifyE2EE(s.env, frame, c.signer, sig.Recover) == nil
			_, err := c.open(s, frame)
			if sigOK != ch.allowed || (err == nil) != ch.allowed {
				return fmt.Errorf("%s = %s: signature ok %t, opened %t, want %t", ch.field, ch.value, sigOK, err == nil, ch.allowed)
			}
		}
		return nil
	})

	redacted := func(query string) error {
		secrets := []string{personal, "13800138000", "415", "555", "2671", "4111", "1111", "192.168", "77.13", "example.com"}
		_, _, res, err := search(toolBody(query), http.Header{
			"X-Client-Test": {personal}, "Cookie": {"a=" + personal}, "X-Forwarded-For": {"203.0.113.7"},
			"User-Agent": {"agent-" + personal}, "Referer": {"https://" + personal + ".example"},
		})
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
		got, err := c.recorded(ctx)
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
		if q := body.Query; q == "" || q != body.Contents.Highlights.Query || q != res.out.SentQuery || !strings.Contains(q, kept) {
			return errors.New("query, contents.highlights.query and sent_query are not the same text")
		}
		for i, s := range secrets {
			if strings.Contains(strings.ToLower(got[0].Body), strings.ToLower(s)) {
				return fmt.Errorf("personal item %d reached mockexa", i)
			}
		}
		allowed := []string{"Accept", "Accept-Encoding", "Content-Length", "Content-Type", "User-Agent", "X-Api-Key"}
		for name, v := range got[0].Header {
			if !slices.Contains(allowed, name) {
				return fmt.Errorf("mockexa got a header it should not: %s", name)
			}
			if leaks(strings.Join(v, " ")) {
				return fmt.Errorf("header %s carries a client value", name)
			}
		}
		return nil
	}
	words := kept + " weather " + personal + "@example.com api_key=" + personal + "K9x2Lm 密码是：" + personal + "Zz9 "
	test("both queries sent to Exa are redacted, no client headers", func() error {
		return redacted(words + "tel 13800138000 call (415) 555-2671 card 4111 1111 1111 1111 host 192.168.77.13")
	})
	// With nothing between them, a rule can take digits from its neighbour.
	test("the same with the numbers next to each other", func() error {
		return redacted(words + "13800138000 (415) 555-2671 4111 1111 1111 1111 192.168.77.13")
	})

	test("a request in the clear is refused on every route", func() error {
		for _, path := range []string{"/tools/run", "/v1/tools/run", "/chat/completions"} {
			status, header, body, err := c.do(ctx, "POST", brokerURL+"/v1/proxy"+path, []byte(`{"model":"web-search","input":`+input+`}`),
				http.Header{"Content-Type": {"application/json"}, "Authorization": {session(listedKey)}})
			if err != nil {
				return err
			}
			if err := refused(&reply{status, header, body}, 400, "encryption_required"); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		}
		return searches(0)
	})

	test("sealed to another key, or without a session: refused", func() error {
		_, other, err := crypto.GenerateRecipientKey()
		if err != nil {
			return err
		}
		for name, to := range map[string]crypto.PublicKey{"another key": other, "no session": c.encPub} {
			s, err := c.seal(to, "web-search", input)
			if err != nil {
				return err
			}
			var h http.Header
			if name == "no session" {
				h = http.Header{"Authorization": nil}
			}
			r, err := c.post(ctx, s, h)
			if err != nil {
				return err
			}
			// The broker's own refusals, in its older {"error":"<text>"} format.
			want := map[string]struct {
				status int
				text   string
			}{"another key": {409, "e2ee_key_mismatch"}, "no session": {400, "validate session"}}[name]
			if r.status != want.status || !strings.Contains(string(r.body), want.text) || leaks(string(r.body)) {
				return fmt.Errorf("%s: %s, want %d %s", name, describe(r), want.status, want.text)
			}
		}
		return searches(0)
	})

	test("an account outside the whitelist and without funds: refused", func() error {
		s, err := c.seal(c.encPub, "web-search", input)
		if err != nil {
			return err
		}
		r, err := c.post(ctx, s, http.Header{"Authorization": {session(otherKey)}})
		if err != nil {
			return err
		}
		if r.status != 400 || !strings.Contains(string(r.body), "get account from contract") || leaks(string(r.body)) {
			return fmt.Errorf("%s, want 400 get account from contract", describe(r))
		}
		return searches(0)
	})

	test("no results: 200, 0 units, results is []", func() error {
		if err := c.mock(ctx, "/mock/mode?mode=empty"); err != nil {
			return err
		}
		_, _, res, err := search(input, nil)
		if err != nil {
			return err
		}
		if res.units != 0 || !strings.Contains(string(res.opened["output"]), `"results":[]`) || !strings.Contains(string(res.opened["output"]), `"redactions":[]`) {
			return fmt.Errorf("units=%d results=%d", res.units, len(res.out.Results))
		}
		return nil
	})

	for _, tc := range []struct {
		name, mode, model, input string
		status                   int
		code                     string
		searches                 int
	}{
		{"Exa keeps answering 429: 502 after 1 + 2 retries", "429", "web-search", input, 502, "tool_backend_failed", 3},
		{"Exa answers 500: 502 tool_backend_failed", "500", "web-search", input, 502, "tool_backend_failed", 1},
		{"Exa refuses the content: 400 invalid_tool_input", "prohibited", "web-search", input, 400, "invalid_tool_input", 1},
		{"Exa does not answer: 502 tool_backend_failed", "timeout", "web-search", input, 502, "tool_backend_failed", 1},
		{"empty query: 400 invalid_tool_input", "ok", "web-search", `{"query":" "}`, 400, "invalid_tool_input", 0},
		{"no query: 400 invalid_tool_input", "ok", "web-search", `{"other":"` + kept + `"}`, 400, "invalid_tool_input", 0},
		{"only personal data: 400 query_empty_after_redaction", "ok", "web-search", toolBody(personal + "@example.com"), 400, "query_empty_after_redaction", 0},
		{"unknown tool: 404 unknown_tool", "ok", "web-fetch", input, 404, "unknown_tool", 0},
	} {
		test(tc.name, func() error {
			if err := c.mock(ctx, "/mock/mode?mode="+tc.mode); err != nil {
				return err
			}
			s, err := c.seal(c.encPub, tc.model, tc.input)
			if err != nil {
				return err
			}
			r, err := c.post(ctx, s, nil)
			if err != nil {
				return err
			}
			if err := refused(r, tc.status, tc.code); err != nil {
				return err
			}
			return searches(tc.searches)
		})
	}

	test("one 429, then a result: 200 after a retry", func() error {
		if err := c.mock(ctx, "/mock/mode?mode=429&times=1"); err != nil {
			return err
		}
		_, _, res, err := search(input, nil)
		if err != nil {
			return err
		}
		if res.units != 1 {
			return fmt.Errorf("units=%d", res.units)
		}
		return searches(2)
	})

	if err := c.mock(ctx, "/mock/reset"); err != nil {
		return err
	}
	if failed > 0 {
		return fmt.Errorf("%d cases failed", failed)
	}
	fmt.Println("all cases passed")
	return nil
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
