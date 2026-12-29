package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// The token recovers to the address broker/config.yaml names as metricsReader,
// over the message the broker checks (monitor.MetricsTokenMessage).
func TestMetricsTokenRecoversTheReader(t *testing.T) {
	cfg, err := os.ReadFile("../broker/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var reader string
	for _, line := range strings.Split(string(cfg), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "metricsReader:"); ok {
			reader = strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	if reader == "" {
		t.Fatal("broker/config.yaml names no metricsReader")
	}
	exp := time.Unix(1900000000, 0)
	tok := metricsToken(metricsKey, provider, exp)
	rest, ok := strings.CutPrefix(tok, "Bearer 1900000000.0x")
	if !ok {
		t.Fatalf("token %q", tok)
	}
	sig, err := hex.DecodeString(rest)
	if err != nil || len(sig) != 65 || (sig[64] != 27 && sig[64] != 28) {
		t.Fatalf("signature %x: %v", sig, err)
	}
	msg := fmt.Sprintf("0g-metrics:%s:%d", strings.ToLower(provider), exp.Unix())
	digest := keccak(append([]byte(fmt.Sprintf("\x19Ethereum Signed Message:\n%d", len(msg))), msg...))
	pub, _, err := ecdsa.RecoverCompact(append([]byte{sig[64]}, sig[:64]...), digest)
	if err != nil {
		t.Fatal(err)
	}
	got := "0x" + hex.EncodeToString(keccak(pub.SerializeUncompressed()[1:])[12:])
	if !strings.EqualFold(got, reader) {
		t.Fatalf("token recovers to %s, config names %s", got, reader)
	}
}

func TestUsageMetricsNeedsEveryOutcome(t *testing.T) {
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	old := brokerURL
	brokerURL = srv.URL
	defer func() { brokerURL = old }()

	body = `# HELP x
broker_tool_usage_write_failures_total{outcome="dropped",service="t"} 0
broker_tool_usage_write_failures_total{outcome="retried",service="t"} 2
broker_tool_usage_write_failures_total{outcome="stalled",service="t"} 1
`
	if err := usageMetrics(context.Background()); err != nil {
		t.Fatal(err)
	}
	body = `broker_tool_usage_write_failures_total{outcome="dropped"} 0
broker_tool_usage_write_failures_total{outcome="retried"} 0
`
	if err := usageMetrics(context.Background()); err == nil {
		t.Fatal("no stalled series, no error")
	}
}
