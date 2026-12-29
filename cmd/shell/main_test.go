package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/tee/teetest"
)

const token = "test-token-with-at-least-32-bytes"

func TestBadConfig(t *testing.T) {
	good := teetest.Serve(t, teetest.Good())
	noCompose := teetest.Good()
	noCompose["Info"] = nil
	for name, c := range map[string]struct{ token, socket, addr string }{
		"no token":       {"", good, "127.0.0.1:0"},
		"short token":    {token[:31], good, "127.0.0.1:0"},
		"spaces":         {token[:31] + "  \n", good, "127.0.0.1:0"},
		"no dstack":      {token, "/nonexistent", "127.0.0.1:0"},
		"no app_compose": {token, teetest.Serve(t, noCompose), "127.0.0.1:0"},
		"bad address":    {token, good, "nowhere"},
	} {
		var log bytes.Buffer
		err := run(context.Background(), c.token, c.socket, c.addr, toolServer, slog.New(slog.NewJSONHandler(&log, nil)))
		if err == nil {
			t.Fatalf("%s: run succeeded", name)
		}
		if c.token != "" && strings.Contains(err.Error()+log.String(), c.token) {
			t.Errorf("%s: the token leaked", name)
		}
	}
}

// pipeLog passes on the address that the server logs.
type pipeLog struct {
	once sync.Once
	addr chan string
}

func (p *pipeLog) Write(b []byte) (int, error) {
	var line struct{ Addr string }
	if json.Unmarshal(b, &line) == nil && line.Addr != "" {
		p.once.Do(func() { p.addr <- line.Addr })
	}
	return len(b), nil
}

// TestRun also stops the server during a request, which must still be answered.
func TestRun(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		stop()
		time.Sleep(300 * time.Millisecond)
	}))
	defer backend.Close()
	log := &pipeLog{addr: make(chan string, 1)}
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, token+"\n", teetest.Serve(t, teetest.Good()), "127.0.0.1:0", backend.URL, slog.New(slog.NewJSONHandler(log, nil)))
	}()
	url := "http://" + <-log.addr
	resp, err := http.Get(url + "/v1/quote?legacy=false")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("ZG-Quote-Signature") == "" {
		t.Errorf("quote: %d %v", resp.StatusCode, resp.Header)
	}
	req, _ := http.NewRequest("GET", url+"/v1/tools", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	if resp, err = http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("tools: %d", resp.StatusCode)
	}
	if err := <-done; err != nil {
		t.Errorf("run = %v", err)
	}
}

// TestFixed has the values of the contract that a test cannot reach otherwise.
func TestFixed(t *testing.T) {
	if listenAddr != ":3080" || toolServer != "http://tool-server:8080" || dstackSocket != "/var/run/dstack.sock" {
		t.Error("an address differs from the contract")
	}
	s := newHTTPServer(nil, slog.Default())
	if s.ReadHeaderTimeout != 10*time.Second || s.IdleTimeout != 90*time.Second || s.ReadTimeout != 15*time.Second ||
		s.WriteTimeout != 75*time.Second || shutdownTimeout != 20*time.Second {
		t.Errorf("timeouts = %v %v %v %v, %v", s.ReadHeaderTimeout, s.ReadTimeout, s.IdleTimeout, s.WriteTimeout, shutdownTimeout)
	}
}
