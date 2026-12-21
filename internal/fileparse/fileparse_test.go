package fileparse

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/tool"
)

const marker = "zqxmarker7731"

func input(name string, file []byte) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"filename": name, "file_data": base64.StdEncoding.EncodeToString(file)})
	return b
}

// newTool returns the tool on top of a file-parser that answers with h.
func newTool(t *testing.T, h http.HandlerFunc) *Tool {
	t.Helper()
	socket := socketPath(t)
	serve(t, socket, h)
	tl, err := New(socket)
	if err != nil {
		t.Fatal(err)
	}
	return tl
}

// socketPath is a short path: on a Mac, those of t.TempDir are too long.
func socketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "fp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "s")
}

func serve(t *testing.T, socket string, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

func unused(t *testing.T) http.HandlerFunc {
	return func(http.ResponseWriter, *http.Request) { t.Error("file-parser was called") }
}

func TestTextFile(t *testing.T) {
	tl := newTool(t, unused(t))
	for _, c := range []struct {
		name, file, text string
		truncated        bool
	}{
		{"plain", " 你好\n" + marker + "\n", " 你好\n" + marker + "\n", false},
		{"named like a PDF, with a form feed", "a\fb", "a\fb", false},
		{"at the limit", strings.Repeat("x", maxText), strings.Repeat("x", maxText), false},
		{"over the limit", strings.Repeat("x", maxText+1), strings.Repeat("x", maxText), true},
		// 200,000 is not a multiple of 3.
		{"cut inside a character", strings.Repeat("搜", maxText/3+1), strings.Repeat("搜", maxText/3), true},
	} {
		res, err := tl.Run(context.Background(), input("x.pdf", []byte(c.file)))
		if want := (output{c.text, 1, c.truncated}); err != nil || res.Output != want || res.Units != 1 {
			t.Errorf("%s: units %d, %v", c.name, res.Units, err)
		}
	}
}

func TestInvalidInput(t *testing.T) {
	tl := newTool(t, unused(t))
	ok := base64.StdEncoding.EncodeToString([]byte(marker))
	for name, c := range map[string]struct {
		in, code string
	}{
		"none":              {``, "invalid_tool_input"},
		"null":              {`null`, "invalid_tool_input"},
		"another type":      {`["` + marker + `"]`, "invalid_tool_input"},
		"no name":           {`{"file_data":"` + ok + `"}`, "invalid_tool_input"},
		"name too long":     {string(input(strings.Repeat("名", 256), []byte("x"))), "invalid_tool_input"},
		"no file":           {`{"filename":"` + marker + `"}`, "invalid_tool_input"},
		"empty file":        {`{"filename":"` + marker + `","file_data":""}`, "invalid_tool_input"},
		"not base64":        {`{"filename":"x","file_data":"` + marker + `!"}`, "invalid_tool_input"},
		"URL-safe base64":   {`{"filename":"x","file_data":"_-_-"}`, "invalid_tool_input"},
		"bytes, not base64": {`{"filename":"x","file_data":[65,66]}`, "invalid_tool_input"},
		"too large":         {string(input("x", bytes.Repeat([]byte("x"), maxFile+1))), "invalid_tool_input"},
		"NUL":               {string(input("x.txt", []byte(marker+"\x00"))), "unsupported_file_type"},
		"not UTF-8":         {string(input("x.txt", []byte(marker+"\xff"))), "unsupported_file_type"},
		"image named PDF":   {string(input("x.pdf", []byte("\x89PNG\r\n\x1a\n"))), "unsupported_file_type"},
	} {
		var raw json.RawMessage
		if c.in != "" {
			raw = json.RawMessage(c.in)
		}
		_, err := tl.Run(context.Background(), raw)
		check(t, name, err, 400, c.code, "")
	}
	// The longest name and the largest file fit.
	in := input(strings.Repeat("名", 255), bytes.Repeat([]byte("x"), maxFile))
	if len(in) > maxInput-1000 {
		t.Errorf("the largest input takes %d bytes", len(in))
	}
	if _, err := tl.Run(context.Background(), in); err != nil {
		t.Error(err)
	}
}

func check(t *testing.T, name string, err error, status int, code, reason string) {
	t.Helper()
	var e *tool.Error
	if !errors.As(err, &e) {
		t.Errorf("%s: err = %v", name, err)
		return
	}
	kind := map[int]string{400: "invalid_request_error", 429: "rate_limit_error", 502: "api_error"}[status]
	if e.Status != status || e.Code != code || e.Type != kind || e.Message == "" || e.Reason != reason {
		t.Errorf("%s: %+v, want %d %s, reason %q", name, e, status, code, reason)
	}
	if strings.Contains(e.Message+e.Reason, marker) {
		t.Errorf("%s: content leaked: %+v", name, e)
	}
}

func TestPDF(t *testing.T) {
	page := strings.Repeat("x", 99_999) // two of them, with the break, make 199,999 bytes
	for _, c := range []struct {
		name  string
		from  parsed
		want  output
		units int
	}{
		{"one page", parsed{"  a\n\f", 1, false}, output{"  a", 1, false}, 1},
		{"blank page in between", parsed{"a\n\f\fb\n\f", 3, false}, output{"a\n\n\nb", 3, false}, 3},
		{"blank pages around", parsed{"\n\f\f a\n\f\f\f", 5, false}, output{" a", 5, false}, 1},
		{"200 pages", parsed{strings.Repeat("a\f", 200), 200, false}, output{strings.Repeat("a\n", 199) + "a", 200, false}, 200},
		{"201 pages", parsed{strings.Repeat("a\f", 200), 201, false}, output{strings.Repeat("a\n", 199) + "a", 201, true}, 200},
		{"more than 200 pages of text", parsed{strings.Repeat("a\f", 201), 201, false}, output{strings.Repeat("a\n", 200) + "a", 201, true}, 200},
		{"pages cut off are free", parsed{page + "\f" + page + "\fb\fc\f", 4, false}, output{page + "\n" + page, 4, true}, 2},
		{"cut inside a page", parsed{page + "\f" + page + "xxx\f", 2, false}, output{page + "\n" + page + "x", 2, true}, 2},
		{"only blanks cut off", parsed{page + "\f" + page + "\n\n\n\f\f\f", 4, false}, output{page + "\n" + page, 4, false}, 2},
		{"cut by file-parser", parsed{"a", 9, true}, output{"a", 9, true}, 1},
		{"more breaks than pages", parsed{"a\fb\fc\f", 1, false}, output{"a\nb\nc", 1, false}, 1},
		{"nothing within the limit", parsed{strings.Repeat(" ", maxText) + "a\f", 1, false}, output{"", 1, true}, 0},
	} {
		file := []byte("%PDF-1.4 " + marker)
		tl := newTool(t, func(w http.ResponseWriter, r *http.Request) {
			if b, _ := io.ReadAll(r.Body); r.Method != "POST" || r.URL.Path != "/parse" || !bytes.Equal(b, file) || r.ContentLength != int64(len(file)) || !r.Close || r.Header.Get("Max-Wait-Ms") != "5000" {
				t.Errorf("file-parser received %s %s, %d bytes", r.Method, r.URL.Path, len(b))
			}
			json.NewEncoder(w).Encode(c.from)
		})
		res, err := tl.Run(context.Background(), input("x.txt", file))
		if err != nil || res.Output != c.want || res.Units != c.units {
			o, _ := res.Output.(output)
			t.Errorf("%s: %d bytes, %d pages, truncated %t, units %d, %v", c.name, len(o.Text), o.Pages, o.Truncated, res.Units, err)
		}
	}
}

func TestParserFails(t *testing.T) {
	pdf := input(marker, []byte("%PDF-1.4 "+marker))
	for _, c := range []struct {
		name   string
		h      http.HandlerFunc
		status int
		code   string
		reason string
	}{
		{"damaged", reply(422, `{"error":"unreadable"}`), 400, "file_parse_failed", "file-parser: unreadable"},
		{"crashed", reply(422, `{"error":"crashed"}`), 400, "file_parse_failed", "file-parser: crashed"},
		{"scan", reply(422, `{"error":"no_text"}`), 400, "file_parse_failed", "file-parser: no_text"},
		{"slow", reply(422, `{"error":"timeout"}`), 400, "file_parse_failed", "file-parser: timeout"},
		{"other reason", reply(422, `{"error":"`+marker+`"}`), 400, "file_parse_failed", "file-parser: unknown"},
		{"busy", reply(503, `{"error":"busy"}`), 429, "tool_busy", "file-parser: busy"},
		{"internal", reply(500, marker), 502, "tool_backend_failed", "file-parser: status 500"},
		{"redirect", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/"+marker, 307) }, 502, "tool_backend_failed", "file-parser: status 307"},
		{"garbage", reply(200, marker), 502, "tool_backend_failed", "file-parser: malformed answer"},
		{"endless answer", reply(200, `{"pages":1,"text":"`+strings.Repeat("x", maxReply)+`"}`), 502, "tool_backend_failed", "file-parser: malformed answer"},
		{"no pages", reply(200, `{}`), 502, "tool_backend_failed", "file-parser: malformed answer"},
		{"disconnect", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, 502, "tool_backend_failed", "file-parser: unreachable"},
	} {
		_, err := newTool(t, c.h).Run(context.Background(), pdf)
		check(t, c.name, err, c.status, c.code, c.reason)
	}

	// Not running yet, running, stopped, and running again.
	socket := socketPath(t)
	tl, err := New(socket)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, err := tl.Run(context.Background(), pdf)
		check(t, "not running", err, 502, "tool_backend_failed", "file-parser: unreachable")
		srv := serve(t, socket, reply(200, `{"text":"a\f","pages":1}`))
		if _, err := tl.Run(context.Background(), pdf); err != nil {
			t.Errorf("running: %v", err)
		}
		srv.Close()
	}

	hang := func(_ http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = newTool(t, hang).Run(ctx, pdf)
	check(t, "no answer", err, 502, "tool_backend_failed", "file-parser: no answer in time")
	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err = newTool(t, hang).Run(ctx, pdf)
	check(t, "caller left", err, 502, "tool_backend_failed", "file-parser: caller left")
}

func TestWaitLeft(t *testing.T) {
	for left, want := range map[time.Duration]time.Duration{40 * time.Second: maxWait, 34 * time.Second: 2 * time.Second, 31 * time.Second: 0} {
		ctx, cancel := context.WithTimeout(context.Background(), left)
		if d := waitLeft(ctx); d > want || d < want-100*time.Millisecond {
			t.Errorf("%v before the deadline: %v, want %v", left, d, want)
		}
		cancel()
	}
}

// TestWaitIsPassedOn checks that file-parser learns how long the file may wait.
func TestWaitIsPassedOn(t *testing.T) {
	var got int
	tl := newTool(t, func(w http.ResponseWriter, r *http.Request) {
		got, _ = strconv.Atoi(r.Header.Get("Max-Wait-Ms"))
		reply(200, `{"text":"a\f","pages":1}`)(w, r)
	})
	ctx, cancel := context.WithTimeout(context.Background(), maxDuration-3*time.Second)
	defer cancel()
	if _, err := tl.Run(ctx, input("x", []byte("%PDF"))); err != nil || got > 2000 || got < 1000 {
		t.Errorf("Max-Wait-Ms = %d, %v", got, err)
	}
}

func TestNew(t *testing.T) {
	for _, bad := range []string{"", "run/s", "http://file-parser:8081", "/" + strings.Repeat("x", maxSocketPath)} {
		if _, err := New(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if tl, err := New("/s"); err != nil || tl.client.Timeout != maxDuration {
		t.Errorf("%+v, %v", tl, err)
	}
}
