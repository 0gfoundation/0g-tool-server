package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/pdfgen"
	"github.com/0gfoundation/0g-tool-server/internal/pdftext"
)

const marker = "zqxmarker7731"

type answer struct {
	Text  string
	Pages int
	Cut   bool
	Error string
}

func TestParse(t *testing.T) {
	parser, err := pdftext.New(1, time.Second)
	if err != nil {
		if os.Getenv("REQUIRE_POPPLER") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	// Padded behind its end: poppler repairs that.
	largest := append(pdfgen.Text("x"), make([]byte, maxFile)...)[:maxFile]
	encrypted := pdfgen.Doc{Pages: []string{marker}, Title: marker, Encrypt: true, UserPassword: "u", Permissions: -4}
	for _, c := range []struct {
		name   string
		body   io.Reader
		status int
		want   answer
	}{
		{"text", bytes.NewReader(pdfgen.Text(marker, "", "中文")), 200, answer{Text: marker + "\n\f\f中文\n\f", Pages: 3}},
		{"encrypted", bytes.NewReader(encrypted.Bytes()), 422, answer{Error: "unreadable"}},
		{"damaged", strings.NewReader("%PDF-1.4 " + marker), 422, answer{Error: "unreadable"}},
		{"scan", bytes.NewReader(pdfgen.Scan()), 422, answer{Error: "no_text"}},
		{"slow", bytes.NewReader(pdfgen.Slow(3_000_000)), 422, answer{Error: "timeout"}},
		{"too large", bytes.NewReader(make([]byte, maxFile+1)), 413, answer{Error: "too_large"}},
		{"too large, length unknown", io.MultiReader(bytes.NewReader(make([]byte, maxFile+1))), 413, answer{Error: "too_large"}},
		{"largest", bytes.NewReader(largest), 200, answer{Text: "x\n\f", Pages: 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var log bytes.Buffer
			srv := httptest.NewServer(newHandler(parser, slog.New(slog.NewJSONHandler(&log, nil))))
			resp, err := http.Post(srv.URL+"/parse", "application/octet-stream", c.body)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			srv.Close() // waits for the log line
			var got answer
			if err := json.Unmarshal(body, &got); err != nil || resp.StatusCode != c.status || got != c.want {
				t.Errorf("response = %d %s, want %d %+v", resp.StatusCode, body, c.status, c.want)
			}
			if strings.Contains(log.String(), marker) || c.status != 200 && strings.Contains(string(body), marker) {
				t.Errorf("content leaked: %s %s", body, &log)
			}
			if strings.Count(log.String(), "\n") != 1 || !strings.Contains(log.String(), `"reason":"`+c.want.Error+`"`) {
				t.Errorf("log = %s", &log)
			}
		})
	}
}

// TestSlowUpload occupies the only slot with an upload that stalls. A large
// file must then be refused, but read, or the answer could get lost; and the
// slot must become free when the upload runs out of time.
func TestSlowUpload(t *testing.T) {
	parser, err := pdftext.New(1, time.Second)
	if err != nil {
		if os.Getenv("REQUIRE_POPPLER") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	srv := httptest.NewServer(newHandler(parser, slog.New(slog.NewJSONHandler(io.Discard, nil))))
	defer srv.Close()
	stalled, w := io.Pipe()
	defer w.Close()
	go http.Post(srv.URL+"/parse", "application/octet-stream", stalled)
	if _, err := io.WriteString(w, "%PDF"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // until the server has the headers

	post := func(body []byte) int {
		resp, err := http.Post(srv.URL+"/parse", "application/octet-stream", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	refused, rec := bytes.NewReader(make([]byte, maxFile)), httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/parse", refused)
	req.Header.Set("Max-Wait-Ms", "100")
	start := time.Now()
	srv.Config.Handler.ServeHTTP(rec, req)
	if d := time.Since(start); d < 100*time.Millisecond || d > 600*time.Millisecond {
		t.Errorf("waited for %v", d)
	}
	if rec.Code != 503 || refused.Len() > 0 {
		t.Errorf("status = %d while the slot is taken, %d bytes unread", rec.Code, refused.Len())
	}
	time.Sleep(1200 * time.Millisecond)
	if code := post(pdfgen.Text("x")); code != 200 {
		t.Errorf("status = %d after the upload ran out of time", code)
	}
}

func TestWaitFor(t *testing.T) {
	for value, want := range map[string]time.Duration{"": maxWait, "0": 0, "1500": 1500 * time.Millisecond, "5000": maxWait, "5001": maxWait, "-1": maxWait, "x": maxWait} {
		r := httptest.NewRequest(http.MethodPost, "/parse", nil)
		r.Header.Set("Max-Wait-Ms", value)
		if d := waitFor(r); d != want {
			t.Errorf("%q: %v, want %v", value, d, want)
		}
	}
}

func TestListen(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "fp") // those of t.TempDir are too long on a Mac
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")

	stale, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false) // as if killed
	stale.Close()
	ln, err := listen(socket)
	if err != nil {
		t.Fatalf("with a stale socket: %v", err)
	}
	if info, err := os.Stat(socket); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("socket: %v, %v", info, err)
	}
	if conn, err := net.Dial("unix", socket); err != nil {
		t.Error(err)
	} else {
		conn.Close()
	}
	ln.Close()

	if err := os.WriteFile(socket, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ln, err := listen(socket); err == nil {
		ln.Close()
		t.Error("replaced a regular file")
	}
	if b, _ := os.ReadFile(socket); string(b) != "x" {
		t.Error("the regular file is gone")
	}
	if ln, err := listen(filepath.Join(dir, "missing", "s")); err == nil {
		ln.Close()
		t.Error("listened in a missing directory")
	}
}
