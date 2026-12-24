package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// The broker gives a body over 1 MiB 5 s plus 1 s for each MiB to arrive, then
// answers 408. allowed is that time for a body of n bytes.
func allowed(n int) time.Duration {
	return 5*time.Second + time.Duration(n)*time.Second/(1<<20)
}

const (
	// toolUpload is within the 10 seconds tool-server has for receiving a
	// request, and tooSlow is not. Only the broker calls tool-server, from the
	// same machine, so neither is expected there.
	toolUpload = 8 * time.Second
	tooSlow    = 20 * time.Second
)

// trickle hands out data evenly over the given time.
type trickle struct {
	data  *bytes.Reader
	size  int
	start time.Time
	over  time.Duration
}

func (r *trickle) Read(p []byte) (int, error) {
	if r.start.IsZero() {
		r.start = time.Now()
	}
	const chunk = 64 << 10
	sent := r.size - r.data.Len()
	time.Sleep(time.Until(r.start.Add(r.over * time.Duration(sent) / time.Duration(r.size))))
	return r.data.Read(p[:min(len(p), chunk)])
}

func (c *client) postSlowly(ctx context.Context, url string, body []byte, h http.Header, over time.Duration) (*reply, error) {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, "POST", url, &trickle{data: bytes.NewReader(body), size: len(body), over: over})
	if err != nil {
		return nil, err
	}
	req.ContentLength, req.Header = int64(len(body)), h
	patient := http.Client{Transport: c.http.Transport, Timeout: 2 * time.Minute}
	resp, err := patient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if took := time.Since(start); err == nil && resp.StatusCode == 200 && took < over*9/10 {
		err = fmt.Errorf("the upload took only %v", took)
	}
	return &reply{resp.StatusCode, resp.Header, out}, err
}

// slow uploads one large PDF slowly: to the broker, and straight to the tool
// server. All at once, to take only as long as the slowest.
func (c *client) slow(ctx context.Context) error {
	t, err := c.newSuite(ctx)
	if err != nil {
		return err
	}
	input := fileBody(t.personal+".pdf", t.pdf(bigDoc(t.personal, 10, maxFile-200_000)))
	direct := func(over time.Duration) <-chan error {
		done := make(chan error, 1)
		go func() {
			r, err := c.postSlowly(ctx, toolURL+"/tools/run", []byte(`{"model":"file-parse","input":`+input+`}`),
				http.Header{"Content-Type": {"application/json"}}, over)
			switch {
			case err != nil:
			case over == toolUpload && r.status != 200, over == tooSlow && (r.status != 400 || errorCode(r.body) != "invalid_tool_input"):
				err = fmt.Errorf("status %d, code %q", r.status, errorCode(r.body))
			}
			done <- err
		}()
		return done
	}
	within, beyond := direct(toolUpload), direct(tooSlow)
	t.runs += 3 // the 408 never reaches tool-server
	s, err := c.seal(c.encPub, "file-parse", input)
	if err != nil {
		return err
	}
	toBroker := func(over time.Duration) (*reply, error) {
		return c.postSlowly(ctx, brokerURL+"/v1/proxy/tools/run", s.body,
			http.Header{"Content-Type": {"application/json"}, "Authorization": {session(listedKey)}}, over)
	}
	limit := allowed(len(s.body))
	fast, slow := limit*8/10, limit+10*time.Second
	t.test(fmt.Sprintf("a %v upload to the broker (limit %v): parsed", fast.Round(time.Second), limit.Round(time.Second)), func() error {
		r, err := toBroker(fast)
		if err != nil {
			return err
		}
		res, err := c.check(ctx, s, r)
		if err == nil && res.units != 10 {
			err = errors.New("not 10 units")
		}
		return err
	})
	t.test(fmt.Sprintf("a %v upload to the broker: 408 request_timeout", slow.Round(time.Second)), func() error {
		start := time.Now()
		r, err := toBroker(slow)
		if err != nil {
			return err
		}
		fmt.Printf("  408 after %v\n", time.Since(start).Round(100*time.Millisecond))
		if err := t.refused(r, 408, "request_timeout"); err != nil {
			return err
		}
		// The caller's fault: the router must not count it against the provider.
		if src := r.header.Get("ZG-Failure-Source"); src != "client" {
			return fmt.Errorf("ZG-Failure-Source %q, want client", src)
		}
		return nil
	})
	t.test("an 8 s upload straight to tool-server: parsed", func() error { return <-within })
	t.test("a 20 s upload straight to tool-server: 400, not 502", func() error { return <-beyond })
	return t.done()
}
