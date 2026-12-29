package main

import (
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
	"sync"
	"time"
)

// The edges of a tool service's broker (#819): the order it refuses callers in,
// its deadlines, routes and attribution. ctl.sh edge runs edge, and around it the
// cases that need the stack changed meanwhile (edge-latency with the usage table
// locked, edge-hang with tool-server paused, edge-idle); ctl.sh edge-nginx runs
// edge-nginx with nginx.tool.conf in front of the broker.

// toolErr is a tool error as the broker writes it.
type toolErr struct {
	status        int
	typ, code     string
	message       string // the broker's own text, never the tool server's
	failureSource string
}

func (t *suite) toolErrIs(r *reply, want toolErr) error {
	if err := t.refused(r, want.status, want.code); err != nil {
		return err
	}
	var e struct {
		Error struct{ Message, Type string } `json:"error"`
	}
	_ = json.Unmarshal(r.body, &e)
	if want.message != "" && e.Error.Message != want.message {
		return fmt.Errorf("message %q, want the broker's %q", e.Error.Message, want.message)
	}
	if src := r.header.Get("ZG-Failure-Source"); src != want.failureSource {
		return fmt.Errorf("ZG-Failure-Source %q, want %q", src, want.failureSource)
	}
	return nil
}

// oldErr checks one of the broker's own refusals, in its {"error":"<text>"} format.
func (t *suite) oldErr(r *reply, status int, text, source string) error {
	if r.status != status || !strings.Contains(string(r.body), text) || t.leaks(string(r.body)) {
		return fmt.Errorf("%s, want %d %q", t.describe(r), status, text)
	}
	if src := r.header.Get("ZG-Failure-Source"); src != source {
		return fmt.Errorf("ZG-Failure-Source %q, want %q", src, source)
	}
	return nil
}

var (
	errBusy    = toolErr{429, "rate_limit_error", "tool_busy", "The tool is busy. Try again later.", "upstream"}
	errBackend = toolErr{502, "api_error", "tool_backend_failed", "The tool backend failed.", "upstream"}
)

// holdFiles keeps n large uploads going to the broker for about over, so that they
// hold the broker's file places (maxFileParseConcurrent) meanwhile. The returned
// function waits for them and reports the first that did not end in 200.
func (t *suite) holdFiles(n int, over time.Duration) (func() error, error) {
	input := fileBody(t.personal+".pdf", t.pdf(bigDoc(t.personal, 10, maxFile-200_000)))
	s, err := t.c.seal(t.c.encPub, "file-parse", input)
	if err != nil {
		return nil, err
	}
	if lim := allowed(len(s.body)); over >= lim {
		return nil, fmt.Errorf("an upload over %v would pass the broker's %v", over, lim)
	}
	errs := make(chan error, n)
	for range n {
		t.runs++
		go func() {
			r, err := t.c.postSlowly(t.ctx, brokerURL+"/v1/proxy/tools/run", s.body,
				http.Header{"Content-Type": {"application/json"}, "Authorization": {session(listedKey)}}, over)
			if err == nil && r.status != 200 {
				err = fmt.Errorf("a held upload: %s", t.describe(r))
			}
			errs <- err
		}()
	}
	time.Sleep(2 * time.Second) // all started, and past the headers
	return func() error {
		var first error
		for range n {
			if err := <-errs; err != nil && first == nil {
				first = err
			}
		}
		return first
	}, nil
}

// stall gives half of rest, then waits before the other half.
type stall struct {
	rest   []byte
	wait   time.Duration
	halved bool
}

func (r *stall) Read(p []byte) (int, error) {
	if len(r.rest) == 0 {
		return 0, io.EOF
	}
	n := len(r.rest)
	if !r.halved {
		n, r.halved = len(r.rest)/2, true
	} else {
		time.Sleep(r.wait)
		r.wait = 0
	}
	n = copy(p, r.rest[:n])
	r.rest = r.rest[n:]
	return n, nil
}

// junk is a body of n bytes the broker refuses before reading it.
func junk(n int) []byte { return bytes.Repeat([]byte("x"), n) }

func (c *client) edge(ctx context.Context) error {
	t, err := c.newSuite(ctx)
	if err != nil {
		return err
	}
	input := toolBody(t.kept + " weather")
	seal := func() (*sealed, error) { return t.c.seal(t.c.encPub, "web-search", input) }

	// The refusals come before the body is read, in this order: an
	// Authorization over 8 KiB; a session that does not parse; a caller outside
	// the whitelist, even with a bad signature; only then the session itself.
	// "Before the body is read": the body is sent over 10 s, and the refusal
	// must come within 2 s, long before the upload could have ended.
	early := func(body []byte, auth string) (*reply, error) {
		start := time.Now()
		r, err := t.c.postSlowly(t.ctx, brokerURL+"/v1/proxy/tools/run", body,
			http.Header{"Content-Type": {"application/json"}, "Authorization": {auth}}, 10*time.Second)
		if err != nil {
			return nil, err
		}
		if took := time.Since(start); took > 2*time.Second {
			return r, fmt.Errorf("refused after %v of a 10 s upload: the body was read first", took.Round(time.Millisecond))
		}
		return r, nil
	}
	t.test("Authorization over 8 KiB: 400 validate session, before the body", func() error {
		r, err := early(junk(2<<20), "Bearer app-sk-"+strings.Repeat("A", 8<<10))
		if err != nil {
			return err
		}
		return t.oldErr(r, 400, "validate session: Authorization header is too long", "client")
	})
	t.test("an Authorization that does not parse: 400 validate session, before the body", func() error {
		r, err := early(junk(2<<20), "Bearer app-sk-not base64")
		if err != nil {
			return err
		}
		return t.oldErr(r, 400, "validate session", "client")
	})
	t.test("no session: 400 validate session", func() error {
		s, err := seal()
		if err != nil {
			return err
		}
		r, err := t.c.post(t.ctx, s, http.Header{"Authorization": nil})
		if err != nil {
			return err
		}
		return t.oldErr(r, 400, "validate session", "client")
	})
	stranger := toolErr{403, "permission_error", "tool_caller_not_allowed", "This account may not call this tool service.", "client"}
	// forge keeps a session's claims (its address among them) with a signature
	// that is not its key's.
	forge := func(auth string) string {
		raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(auth, "Bearer app-sk-"))
		bar := bytes.LastIndexByte(raw, '|')
		forged := append(slices.Clone(raw[:bar+1]), []byte("0x"+strings.Repeat("11", 65))...)
		return "Bearer app-sk-" + base64.StdEncoding.EncodeToString(forged)
	}
	t.test("outside the whitelist, a bad signature: 403 before the signature", func() error {
		r, err := t.c.post(t.ctx, &sealed{body: junk(1 << 10)}, http.Header{"Authorization": {forge(session(otherKey))}})
		if err != nil {
			return err
		}
		return t.toolErrIs(r, stranger)
	})
	// The whitelisted address is public: only the signature keeps anyone else
	// from calling as it.
	t.test("the whitelisted address, a bad signature: 400 validate session, before the body", func() error {
		r, err := early(junk(12<<20), forge(session(listedKey)))
		if err != nil {
			return err
		}
		return errors.Join(t.oldErr(r, 400, "validate session", "client"), t.backendCalls(0))
	})
	t.test("outside the whitelist, a 12 MB body: 403 before it is read", func() error {
		r, err := early(junk(12<<20), session(otherKey))
		if err != nil {
			return err
		}
		return errors.Join(t.toolErrIs(r, stranger), t.backendCalls(0))
	})

	// A small body is given 5 s too (5 s + length / 1 MiB/s): half of it, then
	// nothing for 9 s. What is checked is that it is refused at about 5 s, before
	// the whole body could have arrived.
	t.test("a small body that stalls halfway: 408 request_timeout after about 5 s", func() error {
		s, err := seal()
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(t.ctx, "POST", brokerURL+"/v1/proxy/tools/run", &stall{rest: s.body, wait: 9 * time.Second})
		if err != nil {
			return err
		}
		req.ContentLength = int64(len(s.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", session(listedKey))
		start := time.Now()
		resp, err := (&http.Client{Transport: t.c.http.Transport, Timeout: time.Minute}).Do(req)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		took := time.Since(start)
		if err != nil {
			return err
		}
		fmt.Printf("       %d after %v (%d bytes)\n", resp.StatusCode, took.Round(100*time.Millisecond), len(s.body))
		if err := t.toolErrIs(&reply{resp.StatusCode, resp.Header, body}, toolErr{408, "invalid_request_error", "request_timeout", "The request body did not arrive in time.", "client"}); err != nil {
			return err
		}
		if took < 4500*time.Millisecond || took > 8*time.Second {
			return fmt.Errorf("408 after %v, want about 5 s", took)
		}
		return t.backendCalls(0)
	})

	// Routes a tool service does not have.
	// The routes other service types register (handler.go), with their own
	// methods: gin answers a wrong method with 404 too, so only these tell.
	// /v1/proxy/other is not a route of any: the proxy's own 404, the caller's.
	t.test("/v1/async and /v1/lora on a tool service: 404", func() error {
		for _, r := range []struct{ m, p string }{
			{"POST", "/v1/async/images/generations"}, {"POST", "/v1/async/images/edits"}, {"GET", "/v1/async/jobs/x"},
			{"POST", "/v1/lora/adapters/deploy"}, {"GET", "/v1/lora/adapters"}, {"GET", "/v1/lora/adapters/x"},
		} {
			status, _, body, err := t.c.do(t.ctx, r.m, brokerURL+r.p, []byte("{}"), http.Header{"Content-Type": {"application/json"}, "Authorization": {session(listedKey)}})
			if err != nil {
				return err
			}
			// gin's own 404: no route, not a handler that found nothing.
			if status != 404 || strings.TrimSpace(string(body)) != "404 page not found" {
				return fmt.Errorf("%s %s: %d %.80s", r.m, r.p, status, body)
			}
		}
		status, h, body, err := t.c.do(t.ctx, "POST", brokerURL+"/v1/proxy/other", []byte("{}"), http.Header{"Authorization": {session(listedKey)}})
		if err == nil && (status != 404 || h.Get("ZG-Failure-Source") != "client") {
			err = fmt.Errorf("/v1/proxy/other: %d %.80s, source %q", status, body, h.Get("ZG-Failure-Source"))
		}
		return err
	})

	// The result declares its length: it ends when written, before the usage is
	// recorded.
	t.test("a result has Content-Length, not chunked", func() error {
		s, err := seal()
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(t.ctx, "POST", brokerURL+"/v1/proxy/tools/run", bytes.NewReader(s.body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", session(listedKey))
		t.runs++
		resp, err := t.c.http.Do(req)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		if resp.StatusCode != 200 || len(resp.TransferEncoding) > 0 || resp.ContentLength != int64(len(body)) {
			return fmt.Errorf("status %d, Transfer-Encoding %v, Content-Length %d for %d bytes", resp.StatusCode, resp.TransferEncoding, resp.ContentLength, len(body))
		}
		_, err = t.c.check(t.ctx, s, &reply{resp.StatusCode, resp.Header, body})
		return err
	})

	// The tool server's text is never passed on: only its code, with the
	// broker's own message. These two codes, as tool-server words them, are not
	// the broker's words (internal/fileparse), so a broker that relayed the text
	// fails here.
	for _, c := range []struct {
		name, file, code, message string
		data                      []byte
	}{
		{"unsupported_file_type", "a.png", "unsupported_file_type", "The file type is not supported.", []byte("\x89PNG\r\n\x1a\n\x00" + t.personal)},
		{"file_parse_failed", "a.pdf", "file_parse_failed", "The file could not be parsed.", []byte("%PDF-1.4\n" + t.personal)},
	} {
		t.test("tool-server's 400 "+c.name+": the broker's own message", func() error {
			s, err := t.c.seal(t.c.encPub, "file-parse", fileBody(c.file, c.data))
			if err != nil {
				return err
			}
			t.runs++
			r, err := t.c.post(t.ctx, s, nil)
			if err != nil {
				return err
			}
			return t.toolErrIs(r, toolErr{400, "invalid_request_error", c.code, c.message, "client"})
		})
	}

	// What the router reads: the same with monitor.enable on and off. One run of
	// ctl.sh edge covers the state that is up (it prints which): run it after up
	// mock and again after up mock monitor-off.
	t.test("attribution: 404 unknown_tool, the broker's own: upstream", func() error {
		s, err := t.c.seal(t.c.encPub, "no-such-tool", input)
		if err != nil {
			return err
		}
		r, err := t.c.post(t.ctx, s, nil)
		if err != nil {
			return err
		}
		return errors.Join(t.toolErrIs(r, toolErr{404, "invalid_request_error", "unknown_tool", "Unknown tool.", "upstream"}), t.backendCalls(0))
	})
	t.test("attribution: Exa answers 500: 502 tool_backend_failed, upstream", func() error {
		if err := t.c.mock(t.ctx, "/mock/mode?mode=500"); err != nil {
			return err
		}
		defer t.c.mock(context.WithoutCancel(t.ctx), "/mock/mode?mode=ok")
		s, err := seal()
		if err != nil {
			return err
		}
		t.runs++
		r, err := t.c.post(t.ctx, s, nil)
		if err != nil {
			return err
		}
		return t.toolErrIs(r, errBackend)
	})
	t.test("attribution: the file places full: 429 tool_busy, upstream", func() error {
		wait, err := t.holdFiles(brokerFilePlaces, 10*time.Second)
		if err != nil {
			return err
		}
		start := time.Now()
		r, err := t.c.post(t.ctx, &sealed{body: junk(2 << 20)}, nil)
		took := time.Since(start)
		if err == nil {
			err = t.toolErrIs(r, errBusy)
		}
		if err == nil && r.header.Get("Retry-After") != "" {
			err = errors.New("a tool 429 with Retry-After")
		}
		fmt.Printf("       429 after %v\n", took.Round(time.Millisecond))
		return errors.Join(err, wait())
	})
	return t.done()
}

// edgeLatency sends n searches one after another while ctl.sh holds the broker's
// usage table locked: each must still come back at once. Twice: each on a new
// connection, and all on one, as the router's pool reuses them.
func (c *client) edgeLatency(ctx context.Context, n int, limit time.Duration) error {
	t, err := c.newSuite(ctx)
	if err != nil {
		return err
	}
	pass := func(fresh bool, n int) func() error {
		return func() error {
			base, ok := c.http.Transport.(*http.Transport)
			if !ok {
				base = http.DefaultTransport.(*http.Transport)
			}
			tr := base.Clone()
			tr.DisableKeepAlives = fresh
			defer tr.CloseIdleConnections()
			var took []string
			var worst time.Duration
			for range n {
				s, err := t.c.seal(t.c.encPub, "web-search", toolBody(t.kept+" weather"))
				if err != nil {
					return err
				}
				t.runs++
				start := time.Now()
				req, err := http.NewRequestWithContext(t.ctx, "POST", brokerURL+"/v1/proxy/tools/run", bytes.NewReader(s.body))
				if err != nil {
					return err
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", session(listedKey))
				resp, err := (&http.Client{Transport: tr, Timeout: time.Minute}).Do(req)
				if err != nil {
					return err
				}
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				d := time.Since(start)
				if err != nil {
					return err
				}
				if _, err := t.c.check(t.ctx, s, &reply{resp.StatusCode, resp.Header, body}); err != nil {
					return err
				}
				took, worst = append(took, d.Round(time.Millisecond).String()), max(worst, d)
			}
			fmt.Printf("       %s\n", strings.Join(took, " "))
			if worst > limit {
				return fmt.Errorf("a search took %v", worst.Round(time.Millisecond))
			}
			return nil
		}
	}
	// First, while the table is surely locked: more searches than the broker's
	// 20 places, one after another. A handler that waits for the usage row
	// keeps its place, so the 21st would get 429.
	places := 30
	t.test(fmt.Sprintf("%d searches in a row, the usage table locked: no 429 (places not held)", places), pass(true, places))
	// While a broker keeps places held, the two below fail with it: its places
	// are still taken by the searches above.
	t.test(fmt.Sprintf("%d searches, the usage table locked, a new connection each: within %v", n, limit), pass(true, n))
	t.test(fmt.Sprintf("%d searches, the usage table locked, one connection: within %v", n, limit), pass(false, n))
	return t.done()
}

// edgeHang runs while ctl.sh has tool-server paused: one call waits for the
// broker's 50 s bound; another hangs up after 2 s.
func (c *client) edgeHang(ctx context.Context) error {
	t, err := c.newSuite(ctx)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	var hungUp error
	wg.Go(func() {
		s, err := t.c.seal(t.c.encPub, "web-search", toolBody(t.kept+" weather"))
		if err != nil {
			hungUp = err
			return
		}
		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		_, err = t.c.post(short, s, nil)
		if !errors.Is(err, context.DeadlineExceeded) {
			hungUp = fmt.Errorf("the call that hangs up: %v", err)
		}
	})
	t.test("tool-server does not answer: 502 tool_backend_failed at the 50 s bound", func() error {
		s, err := t.c.seal(t.c.encPub, "web-search", toolBody(t.kept+" weather"))
		if err != nil {
			return err
		}
		start := time.Now()
		r, err := t.c.post(t.ctx, s, nil)
		if err != nil {
			return err
		}
		took := time.Since(start)
		fmt.Printf("       %d after %v\n", r.status, took.Round(100*time.Millisecond))
		if took < 49*time.Second || took > 56*time.Second {
			return fmt.Errorf("answered after %v, want about 50 s", took)
		}
		return t.toolErrIs(r, errBackend)
	})
	wg.Wait()
	t.test("a caller that hung up after 2 s", func() error { return hungUp })
	return t.done()
}

// edgeIdle calls after the broker's connections to tool-server have been idle
// for each gap: never a 502.
func (c *client) edgeIdle(ctx context.Context, gaps []time.Duration) error {
	t, err := c.newSuite(ctx)
	if err != nil {
		return err
	}
	search := func() error {
		_, _, _, err := t.search(toolBody(t.kept+" weather"), nil)
		return err
	}
	if err := search(); err != nil {
		return err
	}
	for _, gap := range gaps {
		time.Sleep(gap)
		t.test(fmt.Sprintf("a search after %v idle: 200", gap), search)
	}
	return t.done()
}

// edgeNginx calls the broker through nginx.tool.conf (NGINX_URL): its public
// routes, a search, and a 12 MB body while the file places are full, which must
// come back as the broker's 429, not one of nginx's errors.
func (c *client) edgeNginx(ctx context.Context) error {
	t, err := c.newSuite(ctx)
	if err != nil {
		return err
	}
	t.test("through nginx, from inside: /v1/tools and /v1/e2ee/pubkey", func() error {
		for _, p := range []string{"/v1/tools", "/v1/e2ee/pubkey"} {
			status, _, body, err := t.c.do(t.ctx, "GET", nginxURL+p, nil, nil)
			if err != nil {
				return err
			}
			if status != 200 {
				return fmt.Errorf("%s: %d %.80s", p, status, body)
			}
		}
		return nil
	})
	t.test("through nginx: a search, verified", func() error {
		s, err := t.c.seal(t.c.encPub, "web-search", toolBody(t.kept+" weather"))
		if err != nil {
			return err
		}
		t.runs++
		status, h, body, err := t.c.do(t.ctx, "POST", nginxURL+"/v1/proxy/tools/run", s.body,
			http.Header{"Content-Type": {"application/json"}, "Authorization": {session(listedKey)}})
		if err != nil {
			return err
		}
		_, err = t.c.check(t.ctx, s, &reply{status, h, body})
		return err
	})
	t.test("through nginx, the file places full: 12 MB gets the broker's 429", func() error {
		wait, err := t.holdFiles(brokerFilePlaces, 10*time.Second)
		if err != nil {
			return err
		}
		var errs []error
		for i := range 3 {
			status, h, body, err := t.c.do(t.ctx, "POST", nginxURL+"/v1/proxy/tools/run", junk(12<<20),
				http.Header{"Content-Type": {"application/json"}, "Authorization": {session(listedKey)}})
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if e := t.toolErrIs(&reply{status, h, body}, errBusy); e != nil {
				errs = append(errs, fmt.Errorf("try %d: %w", i+1, e))
			}
		}
		return errors.Join(append(errs, wait())...)
	})
	return t.done()
}

// edgePublic runs from client-outside, on a network nginx.tool.conf does not
// let through to the broker's other routes: the public routes must answer,
// any other path must be refused by nginx.
func (c *client) edgePublic(ctx context.Context) error {
	failed := 0
	check := func(name string, f func() error) {
		start := time.Now()
		err := f()
		verdict := "PASS"
		if err != nil {
			failed++
			verdict = "FAIL"
		}
		fmt.Printf("%s  %-62s %6dms\n", verdict, name, time.Since(start).Milliseconds())
		if err != nil {
			fmt.Println("      ", err)
		}
	}
	get := func(p string) (int, []byte, error) {
		status, _, body, err := c.do(ctx, "GET", nginxURL+p, nil, nil)
		return status, body, err
	}
	check("through nginx, from outside: other paths and /stub_status are refused (403)", func() error {
		for _, p := range []string{"/v1/account", "/v1/logs", "/v1/admin/reconciliation", "/v1/models", "/internal/v1/adapter-keys", "/stub_status"} {
			status, body, err := get(p)
			if err != nil {
				return err
			}
			if status != 403 || !strings.Contains(string(body), "nginx") {
				return fmt.Errorf("%s: %d %.80s, want nginx's 403", p, status, body)
			}
		}
		return nil
	})
	check("through nginx, from outside: /v1/tools, /v1/e2ee/pubkey, /v1/quote", func() error {
		for _, p := range []string{"/v1/tools", "/v1/e2ee/pubkey", "/v1/quote"} {
			status, body, err := get(p)
			if err != nil {
				return err
			}
			if status != 200 {
				return fmt.Errorf("%s: %d %.80s", p, status, body)
			}
		}
		return nil
	})
	// /v1/proxy: the broker answers, not nginx (the router fetches a result's
	// signature here, and calls the tool).
	check("through nginx, from outside: /v1/proxy reaches the broker", func() error {
		status, _, body, err := c.do(ctx, "GET", nginxURL+"/v1/proxy/signature/"+fmt.Sprint(time.Now().UnixNano()), nil, nil)
		if err != nil {
			return err
		}
		if strings.Contains(string(body), "nginx") {
			return fmt.Errorf("signature: %d from nginx, not the broker", status)
		}
		status, _, body, err = c.do(ctx, "POST", nginxURL+"/v1/proxy/tools/run", []byte("{}"), http.Header{"Content-Type": {"application/json"}})
		if err != nil {
			return err
		}
		if status != 400 || !strings.Contains(string(body), "validate session") {
			return fmt.Errorf("tools/run with no session: %d %.80s, want the broker's 400 validate session", status, body)
		}
		return nil
	})
	if failed > 0 {
		return fmt.Errorf("%d cases failed", failed)
	}
	return nil
}
