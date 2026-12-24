package pdftext

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/pdfgen"
)

// newParser skips the test where poppler is missing, unless REQUIRE_POPPLER is set. It also
// checks that the test leaves no file and no process behind.
func newParser(t *testing.T, limit time.Duration) *Parser {
	t.Helper()
	p, err := New(1, limit)
	if err != nil {
		if os.Getenv("REQUIRE_POPPLER") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Cleanup(func() {
		if left, _ := os.ReadDir(dir); len(left) > 0 {
			t.Errorf("%d temporary files are left", len(left))
		}
		if left := popplers(); len(left) > 0 {
			t.Errorf("processes are left: %q", left)
		}
	})
	return p
}

// popplers lists the running poppler processes.
func popplers() (found []string) {
	files, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, f := range files {
		if b, _ := os.ReadFile(f); bytes.Contains(b, []byte("pdftotext")) || bytes.Contains(b, []byte("pdfinfo")) || bytes.Contains(b, []byte("pdftoppm")) || bytes.Contains(b, []byte("pdfimages")) {
			found = append(found, string(b))
		}
	}
	return found
}

func parse(p *Parser, file []byte) (Result, error) {
	return p.Parse(context.Background(), 0, func(time.Time) io.Reader { return bytes.NewReader(file) })
}

func TestParse(t *testing.T) {
	p := newParser(t, 30*time.Second)
	var first200 strings.Builder
	for i := 1; i <= 200; i++ {
		fmt.Fprintf(&first200, "word %d\n\f", i)
	}
	three := string(pdfgen.Numbered("word", 3))
	for _, c := range []struct {
		name  string
		file  []byte
		text  string
		pages int
	}{
		{"one page", pdfgen.Text("hello"), "hello\n\f", 1},
		{"Chinese and a blank page", pdfgen.Text("第一页，你好", "", "third"), "第一页，你好\n\f\fthird\n\f", 3},
		{"blank pages around", pdfgen.Text("", "x", ""), "\fx\n\f\f", 3},
		{"200 pages", pdfgen.Numbered("word", 200), first200.String(), 200},
		{"201 pages", pdfgen.Numbered("word", 201), first200.String(), 201},
		{"title with line breaks", pdfgen.Doc{Pages: []string{"x"}, Title: "a\nPage 7\nb Pages: 7\n"}.Bytes(), "x\n\f", 1},
		{"page tree that claims more", []byte(strings.Replace(three, "/Count 3", "/Count 9", 1)), "word 1\n\fword 2\n\fword 3\n\f", 9},
		{"page that is missing", []byte(strings.Replace(three, "/Kids [8 0 R 10 0 R", "/Kids [8 0 R 90 0 R", 1)), "word 1\n\fword 3\n\f", 3},
		{"form feeds in the text", pdfgen.Doc{Pages: []string{"xB", "", "By"}, ToUnicode: "0041000C000C0041"}.Bytes(), "xA  A\n\f\fA  Ay\n\f", 3},
		{"no password needed to open", pdfgen.Doc{Pages: []string{"open"}, Encrypt: true, Permissions: -4}.Bytes(), "open\n\f", 1},
		{"nothing permitted", pdfgen.Doc{Pages: []string{"open"}, Encrypt: true, Permissions: -3904}.Bytes(), "open\n\f", 1},
	} {
		res, err := parse(p, c.file)
		cut := strings.HasPrefix(c.name, "page t") // a page is not there
		if err != nil || res != (Result{Text: c.text, Pages: c.pages, Cut: cut}) {
			t.Errorf("%s: %d pages, cut %t, %q, %v", c.name, res.Pages, res.Cut, res.Text, err)
		}
	}
}

func TestBadFiles(t *testing.T) {
	p := newParser(t, 30*time.Second)
	three := pdfgen.Numbered("word", 3)
	for _, c := range []struct {
		name string
		file []byte
		want error
	}{
		{"needs a password", pdfgen.Doc{Pages: []string{"x"}, Encrypt: true, UserPassword: "u", Permissions: -4}.Bytes(), ErrUnreadable},
		{"cut in half", three[:len(three)/2], ErrUnreadable},
		{"not a PDF", []byte("%PDF-1.4\njunk"), ErrUnreadable},
		{"empty", nil, ErrUnreadable},
		{"no pages", bytes.Replace(three, []byte("/Count 3"), []byte("/Count 0"), 1), ErrUnreadable},
		{"scan", pdfgen.Scan(), ErrNoText},
		{"blank", pdfgen.Text("", ""), ErrNoText},
	} {
		if res, err := parse(p, c.file); err != c.want || res != (Result{}) {
			t.Errorf("%s: %+v, %v, want %v", c.name, res, err, c.want)
		}
	}
}

func TestBomb(t *testing.T) {
	p := newParser(t, 30*time.Second)
	file := pdfgen.Bomb(150) // 96 MB of text
	res, err := parse(p, file)
	if err != nil || !res.Cut || len(res.Text) != maxText || strings.Count(res.Text, "\f") == 0 || res.Pages != 150 {
		t.Errorf("%d bytes of PDF: %d bytes, %d pages, cut %t, %v", len(file), len(res.Text), res.Pages, res.Cut, err)
	}
}

func TestTimeout(t *testing.T) {
	p := newParser(t, 500*time.Millisecond)
	file := pdfgen.Slow(3_000_000)
	start := time.Now()
	if _, err := parse(p, file); err != ErrTimeout {
		t.Errorf("err = %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
	// The slot is free again.
	if _, err := parse(p, pdfgen.Text("x")); err != nil {
		t.Errorf("next file: %v", err)
	}
}

func TestMemoryLimit(t *testing.T) {
	newParser(t, 0)
	// dd holds one block in memory: a quarter of the limit works, twice does not.
	for size, fails := range map[int]bool{maxMemory / 4: false, maxMemory * 2: true} {
		if err := run(context.Background(), io.Discard, "dd", "if=/dev/zero", "of=/dev/null", "count=1", fmt.Sprintf("bs=%dk", size)); (err != nil) != fails {
			t.Errorf("%d KiB: %v", size, err)
		}
	}
}

func TestCrash(t *testing.T) {
	newParser(t, 0)
	if err := run(context.Background(), io.Discard, "sh", "-c", "kill -ABRT $$"); err != ErrCrashed {
		t.Errorf("err = %v", err)
	}
}

func TestSlots(t *testing.T) {
	p := newParser(t, 30*time.Second)
	opened, release := make(chan struct{}), make(chan struct{})
	done := make(chan error)
	go func() {
		_, err := p.Parse(context.Background(), 0, func(time.Time) io.Reader {
			close(opened)
			<-release
			return bytes.NewReader(pdfgen.Text("x"))
		})
		done <- err
	}()
	<-opened
	never := func(time.Time) io.Reader { t.Error("a waiting file was read"); return nil }
	if _, err := p.Parse(context.Background(), 50*time.Millisecond, never); err != ErrBusy {
		t.Errorf("err = %v", err)
	}
	gone, leave := context.WithCancel(context.Background())
	leave()
	if _, err := p.Parse(gone, time.Second, never); err != context.Canceled {
		t.Errorf("err = %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// TestCallerLeaves checks that the work ends with the request.
func TestCallerLeaves(t *testing.T) {
	p := newParser(t, 30*time.Second)
	file := pdfgen.Slow(3_000_000)
	ctx, leave := context.WithCancel(context.Background())
	start := time.Now()
	_, err := p.Parse(ctx, 0, func(time.Time) io.Reader {
		time.AfterFunc(500*time.Millisecond, func() {
			if len(popplers()) == 0 {
				t.Error("nothing was running")
			}
			leave()
		})
		return bytes.NewReader(file)
	})
	if err != context.Canceled || time.Since(start) > 2*time.Second {
		t.Errorf("err = %v after %v", err, time.Since(start))
	}
}

func TestFailedUpload(t *testing.T) {
	p := newParser(t, 30*time.Second)
	broken := errors.New("broken")
	_, err := p.Parse(context.Background(), 0, func(time.Time) io.Reader {
		return io.MultiReader(strings.NewReader("%PDF"), errReader{broken})
	})
	if !errors.Is(err, broken) {
		t.Errorf("err = %v", err)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// TestImitatedPageCount checks that a file cannot say how much it costs. pdfinfo
// prints the title before the page count and the subtype behind it.
func TestImitatedPageCount(t *testing.T) {
	p := newParser(t, 30*time.Second)
	for _, d := range []pdfgen.Doc{
		{Title: "a\nPages:           7\nb"},
		{Subtype: "PDF/X-3:2002\nPages:           1"},
		{Subtype: "PDF/X-3:2002\nPages: x"},
		{Subtype: "PDF/X-3:2002\nPages: 1" + strings.Repeat("\nPage ", 5000)},
		{Subtype: strings.Repeat("\nPage ", 5000) + "\nPages: 1"},
	} {
		d.Pages = []string{"x", "y", "z"}
		for _, limit := range []int{-1, 0, 10} {
			if res, _, err := parseScans(p, d.Bytes(), limit); err != ErrUnreadable {
				t.Errorf("%.40q, %d: %d pages, %v", d.Title+d.Subtype, limit, res.Pages, err)
			}
		}
	}
}

func TestLongLine(t *testing.T) {
	l := &pageLines{}
	for range 100 {
		l.Write([]byte("Page 1 and so on"))
	}
	if len(l.line) != 100 {
		t.Errorf("%d bytes are kept", len(l.line))
	}
}

func TestPageCount(t *testing.T) {
	for info, want := range map[string]int{
		"Title: x\nPages:           12\nEncrypted: no\n": 12,
		"Title: Pages: 9\n Pages: 9\nPages: 3\n":         3,
		"Pages: 3\nx\nPages: 3\n":                        0,
		"Pages:\nPages: 3\n":                             0,
		"":                                               0,
		"Pages: many\n":                                  0,
	} {
		for _, size := range []int{1, 7, 1000} { // it is written in pieces
			l := &pageLines{}
			for part := range slices.Chunk([]byte(info), size) {
				l.Write(part)
			}
			if n, err := pageCount(l.lines); n != want || (err != nil) != (want == 0) {
				t.Errorf("%q: %d, %v", info, n, err)
			}
		}
	}
}

func TestMarkPages(t *testing.T) {
	for _, c := range []struct {
		broken, plain, want string
		pages               int
	}{
		{"a\fb\f", "ab", "a\fb\f", 2},
		{"a\fa\f\fa\f", "a\faa", "a a\f\fa\f", 3},
		{"\f\f\f", "\f", " \f\f", 2},
		{"a\fb", "abcd", "a\fb", 1}, // cut
	} {
		if text, pages := markPages(c.broken, c.plain); text != c.want || pages != c.pages {
			t.Errorf("%q, %q: %q, %d", c.broken, c.plain, text, pages)
		}
	}
}

func TestHead(t *testing.T) {
	full := 0
	w := &head{limit: 5, full: func() { full++ }}
	for _, s := range []string{"abc", "de"} {
		fmt.Fprint(w, s)
	}
	if w.cut || full != 0 {
		t.Error("cut at the limit")
	}
	if n, err := fmt.Fprint(w, "fg"); n != 2 || err != nil || !w.cut || full != 1 || w.buf.String() != "abcde" {
		t.Errorf("%d, %v, cut %t, full %d, %q", n, err, w.cut, full, &w.buf)
	}
}
