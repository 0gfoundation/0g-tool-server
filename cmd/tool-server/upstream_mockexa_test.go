//go:build mockexa

package main

import (
	"context"
	"log/slog"
	"testing"
	"time"
)

func TestMockUpstream(t *testing.T) {
	up, err := newUpstream(env(nil))
	if err != nil || up.exaURL != "http://mockexa:8080" || up.listenAddr != ":8080" {
		t.Errorf("default = %+v, %v", up, err)
	}
	up, err = newUpstream(env(map[string]string{"EXA_BASE_URL": "http://127.0.0.1:1", "LISTEN_ADDR": "127.0.0.1:0"}))
	if err != nil || up.exaURL != "http://127.0.0.1:1" || up.listenAddr != "127.0.0.1:0" {
		t.Errorf("configured = %+v, %v", up, err)
	}
	up.exaURL = "https://api.exa.ai"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // should it start after all
	defer cancel()
	if err := run(ctx, env(map[string]string{"EXA_API_KEY": "k"}), up, slog.Default(), nil); err == nil {
		t.Error("the test build accepts the real Exa")
	}
}
