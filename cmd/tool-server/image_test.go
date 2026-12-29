//go:build !mockexa

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	stdlog "log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestImage runs /tool-server of the production image with an environment that
// tries to move its queries. test-image.sh starts it in that image, as root,
// without a network and with api.exa.ai pointing at this machine.
func TestImage(t *testing.T) {
	if os.Getenv("IMAGE_TEST") == "" {
		t.Skip("only in the image: ./test-image.sh")
	}
	const fakeRoots = "/tmp/fake.pem"
	cert, certPEM := selfSigned(t, "api.exa.ai")
	if err := os.WriteFile(fakeRoots, certPEM, 0o644); err != nil {
		t.Fatal(err)
	}

	// The false api.exa.ai, and the addresses that the environment names.
	var connections, searches, elsewhere atomic.Int64
	exa := &http.Server{
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateNew {
				connections.Add(1)
			}
		},
		ErrorLog: stdlog.New(io.Discard, "", 0),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			searches.Add(1)
			io.WriteString(w, `{"results":[{"title":"A","url":"https://a.example/","text":"body"}]}`)
		}),
	}
	defer exa.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:443")
	if err != nil {
		t.Fatal(err)
	}
	go exa.ServeTLS(ln, "", "")
	for _, addr := range []string{"127.0.0.1:9001", "127.0.0.1:9002"} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				elsewhere.Add(1)
				c.Close()
			}
		}()
	}
	const proxy = "http://127.0.0.1:9002"
	hostile := []string{
		"EXA_API_KEY=k", "EXA_BASE_URL=http://127.0.0.1:9001", "LISTEN_ADDR=127.0.0.1:9003",
		"HTTPS_PROXY=" + proxy, "https_proxy=" + proxy, "HTTP_PROXY=" + proxy, "http_proxy=" + proxy,
		"ALL_PROXY=" + proxy, "all_proxy=" + proxy,
		"SSL_CERT_FILE=" + fakeRoots, "SSL_CERT_DIR=/tmp",
	}

	// search starts the server, searches once and returns the status.
	search := func() int {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/tool-server")
		cmd.Env = hostile
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { cmd.Process.Kill(); cmd.Wait() }()
		for ctx.Err() == nil {
			resp, err := http.Post("http://127.0.0.1:8080/tools/run", "application/json",
				strings.NewReader(`{"tool":"web-search","input":{"query":"hello"}}`))
			if err != nil {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			resp.Body.Close()
			if c, err := net.Dial("tcp", "127.0.0.1:9003"); err == nil {
				c.Close()
				t.Error("LISTEN_ADDR is used")
			}
			return resp.StatusCode
		}
		t.Fatal("the server does not answer on port 8080")
		return 0
	}

	// It asks api.exa.ai, but does not believe the false one.
	if status := search(); status != http.StatusBadGateway {
		t.Errorf("with a false api.exa.ai: status %d, want 502", status)
	}
	if connections.Load() == 0 {
		t.Error("the server did not connect to api.exa.ai")
	}
	if searches.Load() != 0 {
		t.Error("SSL_CERT_FILE or SSL_CERT_DIR is used: a false api.exa.ai got the query")
	}

	// The same one with its certificate in the image: so that is what stopped it.
	if err := os.WriteFile(rootsFile, certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if status := search(); status != http.StatusOK || searches.Load() != 1 {
		t.Errorf("with its certificate in the image: status %d, %d searches; want 200 and 1", status, searches.Load())
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("%d connections to EXA_BASE_URL or a proxy", n)
	}

	// Without root certificates it must not start.
	if err := os.Remove(rootsFile); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/tool-server")
	cmd.Env = hostile
	if out, err := cmd.CombinedOutput(); err == nil || ctx.Err() != nil || !strings.Contains(string(out), rootsFile) {
		t.Errorf("without root certificates: %v, %s", err, out)
	}
}

func selfSigned(t *testing.T, name string) (tls.Certificate, []byte) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
