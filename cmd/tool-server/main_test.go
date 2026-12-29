package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	stdlog "log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/exa"
	"github.com/0gfoundation/0g-tool-server/internal/fileparse"
	"github.com/0gfoundation/0g-tool-server/internal/tool"
	"github.com/0gfoundation/0g-tool-server/internal/websearch"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestBadConfig(t *testing.T) {
	key := map[string]string{"EXA_API_KEY": "secret-key-value"}
	good := upstream{exaURL: "http://127.0.0.1:1", listenAddr: "127.0.0.1:0"}
	for name, c := range map[string]struct {
		env map[string]string
		up  upstream
	}{
		"no key":       {nil, good},
		"blank key":    {map[string]string{"EXA_API_KEY": " \n"}, good},
		"bad base URL": {key, upstream{exaURL: "api.exa.ai", listenAddr: "127.0.0.1:0"}},
		"no roots":     {key, upstream{exaURL: "https://api.exa.ai", listenAddr: "127.0.0.1:0"}},
		"bad parser":   {map[string]string{"EXA_API_KEY": "secret-key-value", "FILE_PARSER_SOCKET": "http://file-parser:8081"}, good},
		"bad address":  {key, upstream{exaURL: "http://127.0.0.1:1", listenAddr: "nowhere"}},
	} {
		var log bytes.Buffer
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // should it start after all
		defer cancel()
		err := run(ctx, env(c.env), c.up, slog.New(slog.NewJSONHandler(&log, nil)), nil)
		if err == nil {
			t.Fatalf("%s: run succeeded", name)
		}
		if strings.Contains(err.Error()+log.String(), "secret-key-value") {
			t.Errorf("%s: the key leaked: %v %s", name, err, &log)
		}
	}
}

func TestTimeouts(t *testing.T) {
	slowest := maxDuration([]tool.Tool{websearch.New(nil)})
	s := newHTTPServer(nil, slowest, slog.Default())
	if d := shutdownTimeout(slowest); d < exa.MaxDuration || d != 18*time.Second {
		t.Errorf("shutdownTimeout = %v", d)
	}
	if s.WriteTimeout != 30*time.Second {
		t.Errorf("WriteTimeout = %v", s.WriteTimeout)
	}
	if s.ReadHeaderTimeout <= 0 || s.ReadTimeout <= 0 || s.IdleTimeout <= 0 || s.WriteTimeout < s.ReadTimeout+exa.MaxDuration {
		t.Errorf("timeouts = %v %v %v %v", s.ReadHeaderTimeout, s.ReadTimeout, s.WriteTimeout, s.IdleTimeout)
	}
}

// TestAllTools checks that the service offers each tool and allows for the time
// that it takes.
func TestAllTools(t *testing.T) {
	longest := map[string]time.Duration{"web-search": exa.MaxDuration, "web-fetch": exa.MaxFetchDuration, "file-parse": 37 * time.Second}
	files, err := fileparse.New("/run/file-parser/file-parser.sock")
	if err != nil {
		t.Fatal(err)
	}
	tools := allTools(nil, files)
	if len(tools) != len(longest) {
		t.Errorf("%d tools, want %d", len(tools), len(longest))
	}
	for _, tl := range tools {
		if d, ok := longest[tl.Name()]; !ok || tl.MaxDuration() != d {
			t.Errorf("%s takes up to %v, want %v", tl.Name(), tl.MaxDuration(), d)
		}
	}
	// README.md has the containers wait 40 seconds.
	if d := shutdownTimeout(maxDuration(tools)); d != 38*time.Second {
		t.Errorf("shutdownTimeout = %v", d)
	}
}

// TestShutdown stops the server during a request, which must still be answered.
func TestShutdown(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		stop()
		time.Sleep(200 * time.Millisecond)
		io.WriteString(w, `{"results":[]}`)
	}))
	defer fake.Close()

	var log bytes.Buffer
	addr, done := make(chan net.Addr, 1), make(chan error, 1)
	go func() {
		done <- run(ctx, env(map[string]string{"EXA_API_KEY": "secret-key-value"}), upstream{exaURL: fake.URL, listenAddr: "127.0.0.1:0"},
			slog.New(slog.NewJSONHandler(&log, nil)), func(a net.Addr) { addr <- a })
	}()
	resp, err := http.Post("http://"+(<-addr).String()+"/tools/run", "application/json",
		strings.NewReader(`{"tool":"web-search","input":{"query":"hello"}}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != 200 {
		t.Errorf("response = %d %s, %v", resp.StatusCode, body, err)
	}
	if err := <-done; err != nil {
		t.Errorf("run = %v", err)
	}
	if stdlog.Writer() != io.Discard {
		t.Error("the standard logger is not silenced")
	}
	if strings.Contains(log.String(), "secret-key-value") {
		t.Errorf("the key leaked: %s", &log)
	}
}

type slowTool struct {
	name    string
	d       time.Duration
	started func()
}

func (s slowTool) Name() string               { return s.name }
func (slowTool) MaxInput() int                { return 100 }
func (s slowTool) MaxDuration() time.Duration { return s.d }
func (s slowTool) Run(context.Context, json.RawMessage) (tool.Result, error) {
	s.started()
	time.Sleep(s.d)
	return tool.Result{Output: "done", Units: 1}, nil
}

// TestSlowestTool stops the server while its slowest tool uses all of its time.
// Without that time, both the write timeout and the shutdown would cut it off.
func TestSlowestTool(t *testing.T) {
	defer func(r, w, s time.Duration) { readTimeout, writeMargin, shutdownMargin = r, w, s }(readTimeout, writeMargin, shutdownMargin)
	readTimeout, writeMargin, shutdownMargin = 200*time.Millisecond, 200*time.Millisecond, 400*time.Millisecond

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	addr, done := make(chan net.Addr, 1), make(chan error, 1)
	go func() {
		done <- serve(ctx, "127.0.0.1:0", slog.New(slog.NewJSONHandler(io.Discard, nil)), func(a net.Addr) { addr <- a },
			slowTool{"slow", time.Second, stop}, slowTool{"quick", time.Millisecond, func() {}})
	}()
	resp, err := http.Post("http://"+(<-addr).String()+"/tools/run", "application/json", strings.NewReader(`{"tool":"slow","input":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, err := io.ReadAll(resp.Body); err != nil || !strings.Contains(string(body), `"output":"done"`) {
		t.Errorf("response = %d %s, %v", resp.StatusCode, body, err)
	}
	if err := <-done; err != nil {
		t.Errorf("serve = %v", err)
	}
}
