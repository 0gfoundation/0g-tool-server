package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/fileparse"
	"github.com/0gfoundation/0g-tool-server/internal/pdfgen"
	"github.com/0gfoundation/0g-tool-server/internal/pdftext"
	"github.com/0gfoundation/0g-tool-server/internal/tool"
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

// TestScans checks what the header asks for and that "checked" is always there
// then: tool-server takes an answer without it for that of an older version.
func TestScans(t *testing.T) {
	parser, err := pdftext.New(1, 10*time.Second)
	if err != nil {
		if os.Getenv("REQUIRE_POPPLER") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	h := newHandler(parser, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	twelve := pdfgen.Doc{Pages: make([]string, 12)}
	for i := range twelve.Pages {
		twelve.Scanned = append(twelve.Scanned, i+1)
	}
	for _, c := range []struct {
		file   []byte
		header string
		status int
		scans  int // -1: not in the answer
		drawn  int
	}{
		{pdfgen.Text("x"), "", 200, -1, 0},
		{pdfgen.Text("x"), "10", 200, 0, 0},
		{twelve.Bytes(), "", 422, -1, 0},
		{twelve.Bytes(), "-1", 422, -1, 0},
		{twelve.Bytes(), "0", 200, 12, 0},
		{twelve.Bytes(), "3", 200, 12, 3},
		{twelve.Bytes(), "99", 200, 12, 10},
	} {
		req := httptest.NewRequest(http.MethodPost, "/parse", bytes.NewReader(c.file))
		if c.header != "" {
			req.Header.Set("Max-Scans", c.header)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var got struct {
			Scans   []pdftext.Scan
			Checked *int
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		scans, drawn := len(got.Scans), 0
		if got.Scans == nil {
			scans = -1
		}
		for _, s := range got.Scans {
			if s.JPEG != nil {
				drawn++
			}
		}
		if rec.Code != c.status || scans != c.scans || drawn != c.drawn {
			t.Errorf("Max-Scans %q: %d, %d scans, %d drawn; want %+v", c.header, rec.Code, scans, drawn, c)
		}
		if (got.Checked != nil) != (c.scans >= 0) {
			t.Errorf("Max-Scans %q: checked is there: %t", c.header, got.Checked != nil)
		}
	}
}

// TestWithToolServer runs both sides of the socket together: they must agree on
// which page is which, and on what is charged for.
func TestWithToolServer(t *testing.T) {
	parser, err := pdftext.New(1, 20*time.Second)
	if err != nil {
		if os.Getenv("REQUIRE_POPPLER") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	dir, err := os.MkdirTemp("/tmp", "fp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ln, err := listen(filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: newHandler(parser, slog.New(slog.NewJSONHandler(io.Discard, nil)))}
	go srv.Serve(ln)
	defer srv.Close()
	tl, err := fileparse.New(filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}

	numbers := func(from, to int) (n []int) {
		for i := from; i <= to; i++ {
			n = append(n, i)
		}
		return n
	}
	// 30 pages with 9 KB of letters without a meaning, but 15 and 17 have none.
	garbled := pdfgen.Doc{Pages: make([]string, 30), Scanned: numbers(1, 30), ToUnicode: "E000"}
	for i := range garbled.Pages {
		if i != 14 && i != 16 {
			garbled.Pages[i] = strings.TrimSuffix(strings.Repeat(strings.Repeat("B", 60)+"\n", 50), "\n")
		}
	}
	// The same without pictures looks blank, because the font is not there. The
	// scan behind is not reached.
	unseen := garbled
	unseen.Scanned, unseen.Pages = []int{30}, slices.Repeat(garbled.Pages[:1], 30)
	numbered := pdfgen.Doc{Pages: make([]string, 40), Scanned: numbers(1, 40)}
	for i := range numbered.Pages {
		numbered.Pages[i] = fmt.Sprintf("Page %d of 40", i+1)
	}
	many := pdfgen.Doc{Pages: slices.Repeat([]string{"Page"}, 150), Many: 100, Scanned: numbers(1, 150)}
	text := strings.TrimSuffix(strings.Repeat(strings.Repeat("a", 60)+"\n", 50), "\n")
	long := pdfgen.Doc{Pages: slices.Repeat([]string{text}, 80), Scanned: numbers(1, 80)}
	// Its first page is not there: the others move up, and nothing is drawn.
	lacking := bytes.Replace(pdfgen.Doc{Pages: []string{"x", text, text, ""}, Scanned: []int{4}}.Bytes(), []byte("/Kids [8 0 R"), []byte("/Kids [90 0 R"), 1)
	// Nothing can be read: letters without a meaning on a broken picture.
	hopeless := pdfgen.Doc{Pages: []string{strings.Repeat("B", 30)}, Broken: []int{1}, ToUnicode: "E000"}
	in, _ := json.Marshal(map[string]any{"filename": "x.pdf", "file_data": hopeless.Bytes(), "ocr_pages": 10})
	var refused *tool.Error
	if _, err := tl.Run(context.Background(), in); !errors.As(err, &refused) || refused.Code != "file_parse_failed" || refused.Reason != "file-parser: no_text" {
		t.Errorf("nothing to read: %v", err)
	}
	for _, c := range []struct {
		name                       string
		file                       []byte
		images, limit, text, units int
		truncated                  bool
	}{
		{"letters without a meaning", garbled.Bytes(), 10, 15, 0, 0, true},
		{"letters without a meaning or a picture", unseen.Bytes(), 0, 0, 23, 23, true},
		{"scans with page numbers", numbered.Bytes(), 10, 30, 0, 0, false},
		{"more pictures than can be listed", many.Bytes(), 10, 140, 0, 0, false},
		{"more text than is returned", long.Bytes(), 0, 0, 66, 66, true},
		{"one page with more text than is kept", pdfgen.Plan(), 0, 0, 1, 1, true},
		{"page that is missing", lacking, 0, 0, 2, 2, true},
	} {
		in, _ := json.Marshal(map[string]any{"filename": "x.pdf", "file_data": c.file, "ocr_pages": 10})
		res, err := tl.Run(context.Background(), in)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		b, _ := json.Marshal(res.Output)
		var out struct {
			Truncated bool
			Parts     []struct {
				Page          int
				Text, Missing string
				Image         []byte
			}
		}
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		images, limit, text := 0, 0, 0
		for i, p := range out.Parts {
			switch {
			case p.Page != i+1:
				t.Fatalf("%s: part %d is page %d", c.name, i+1, p.Page)
			case p.Image != nil:
				images++
			case p.Missing == "limit":
				limit++
			case p.Missing == "":
				text++
			}
		}
		if images != c.images || limit != c.limit || text != c.text || res.Units != c.units || out.Truncated != c.truncated {
			t.Errorf("%s: %d images, %d over the limit, %d text, units %d, truncated %t; want %d, %d, %d, %d, %t", c.name,
				images, limit, text, res.Units, out.Truncated, c.images, c.limit, c.text, c.units, c.truncated)
		}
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
