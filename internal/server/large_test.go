package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/tool"
)

type blockingTool struct {
	fakeTool
	running chan time.Duration // what is left until the deadline
	release chan struct{}
}

func (b blockingTool) Run(ctx context.Context, _ json.RawMessage) (tool.Result, error) {
	left := time.Duration(0)
	if d, ok := ctx.Deadline(); ok {
		left = time.Until(d)
	}
	b.running <- left
	<-b.release
	return tool.Result{}, nil
}

// timedReader notes when it is first read.
type timedReader struct {
	io.Reader
	first time.Time
}

func (r *timedReader) Read(p []byte) (int, error) {
	if r.first.IsZero() {
		r.first = time.Now()
	}
	return r.Reader.Read(p)
}

// slowReader waits before its first byte.
type slowReader struct {
	io.Reader
	delay time.Duration
}

func (r *slowReader) Read(p []byte) (int, error) {
	time.Sleep(r.delay)
	r.delay = 0
	return r.Reader.Read(p)
}

// TestLargeRequests fills the slots with large requests: another one must not
// be read while it waits, and small ones must still run.
func TestLargeRequests(t *testing.T) {
	b := blockingTool{fakeTool{"slow", 2 << 20, nil}, make(chan time.Duration), make(chan struct{})}
	s := newServer(slog.New(slog.NewJSONHandler(io.Discard, nil)), b)
	s.largeWait = 50 * time.Millisecond
	h := s.handler()
	request := func(body io.Reader) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/tools/run", body))
		return w
	}
	small := `{"model":"slow","input":"x"}`
	large := `{"model":"slow","input":"` + strings.Repeat("x", 1<<20) + `"}`

	done := make(chan int)
	run := func(body io.Reader) { go func() { done <- request(body).Code }() }
	for range largeSlots - 1 {
		run(strings.NewReader(large))
		if left := <-b.running; left <= 0 || left > b.MaxDuration() {
			t.Errorf("a large request has %v left", left)
		}
	}
	run(io.MultiReader(strings.NewReader(small))) // of unknown size: counts as large
	<-b.running

	// Over a connection, where a body that is not read can cost the answer.
	srv := httptest.NewServer(h)
	defer srv.Close()
	for size, want := range map[int]int{2<<20 - 100: 429, 2<<20 + 100: 400} {
		resp, err := http.Post(srv.URL+"/tools/run", "application/json", strings.NewReader(strings.Repeat("x", size)))
		if err != nil {
			t.Fatalf("%d bytes: %v", size, err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%d bytes: status %d, want %d", size, resp.StatusCode, want)
		}
	}
	tooLarge := strings.NewReader(strings.Repeat("x", 2<<20+100))
	if w := request(tooLarge); w.Code != 400 || tooLarge.Len() > 0 {
		t.Errorf("over the limit: %d, %d bytes unread", w.Code, tooLarge.Len())
	}
	waiting := &timedReader{Reader: strings.NewReader(large)}
	start := time.Now()
	if w := request(waiting); w.Code != 429 || !strings.Contains(w.Body.String(), `"type":"rate_limit_error","code":"tool_busy"`) || waiting.first.Sub(start) < s.largeWait {
		t.Errorf("one too many: %d %s, read after %v", w.Code, w.Body, waiting.first.Sub(start))
	}
	run(strings.NewReader(small))
	if left := <-b.running; left != 0 {
		t.Errorf("a small request has a deadline in %v", left)
	}

	// The time spent waiting counts.
	s.largeWait = time.Second
	run(strings.NewReader(large))
	time.Sleep(200 * time.Millisecond)
	for range largeSlots + 1 { // one of these is the small request
		b.release <- struct{}{}
	}
	if left := <-b.running; left > b.MaxDuration()-100*time.Millisecond {
		t.Errorf("a request that waited has %v left", left)
	}

	b.release <- struct{}{}
	run(&slowReader{strings.NewReader(large), 300 * time.Millisecond})
	if left := <-b.running; left < b.MaxDuration()-200*time.Millisecond {
		t.Errorf("a request that was slow to arrive has %v left", left)
	}

	close(b.release)
	for range largeSlots + 3 {
		if code := <-done; code != 200 {
			t.Errorf("status = %d", code)
		}
	}
	run(strings.NewReader(large)) // a slot is free again
	<-b.running
	if code := <-done; code != 200 {
		t.Errorf("status = %d", code)
	}
}
