package main

import (
	"bytes"
	"net"
	"net/http"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/tee/teetest"
)

// TestImage starts /tool-shell of the image, asks it for its tools and stops
// it. test-shell-image.sh runs it in that image, as the image's user, without a
// network and with tool-server pointing at this machine.
func TestImage(t *testing.T) {
	if os.Getenv("IMAGE_TEST") == "" {
		t.Skip("only in the image: ./test-shell-image.sh")
	}
	if err := os.Symlink(teetest.Serve(t, teetest.Good()), dstackSocket); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	toolServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			w.WriteHeader(http.StatusNotFound)
		}
	})}
	defer toolServer.Close()
	go toolServer.Serve(ln)

	const proxy = "http://127.0.0.1:9" // nothing listens there
	var out bytes.Buffer
	cmd := exec.Command("/tool-shell")
	cmd.Env = []string{"TOOL_TOKEN_STAGING=" + token, "TOOL_TOKEN_MAINNET=" + mainnetToken, "HTTP_PROXY=" + proxy, "http_proxy=" + proxy}
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	req, _ := http.NewRequest("GET", "http://127.0.0.1:3080/v1/tools", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	var resp *http.Response
	for range 200 { // 20 seconds
		if resp, err = http.DefaultClient.Do(req); err == nil {
			break
		}
		select {
		case err := <-exited:
			t.Fatalf("it does not start: %v: %s", err, &out)
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err != nil {
		cmd.Process.Kill()
		<-exited // before out is read
		t.Fatalf("no answer on port 3080: %v: %s", err, &out)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("tools: %d", resp.StatusCode)
	}

	cmd.Process.Signal(syscall.SIGTERM)
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("stopped with %v: %s", err, &out)
		}
	case <-time.After(shutdownTimeout + 5*time.Second):
		cmd.Process.Kill()
		t.Error("it does not stop")
	}
}
