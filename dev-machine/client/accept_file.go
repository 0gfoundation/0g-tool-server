package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/pdfgen"
)

const maxFile = 7 << 20 // of the file-parse tool

func fileBody(name string, file []byte) string {
	b, _ := json.Marshal(map[string]string{"filename": name, "file_data": base64.StdEncoding.EncodeToString(file)})
	return string(b)
}

// bigPDF has the given number of pages with one line each, and comments of
// random bytes, which do not compress: it is a little smaller than size bytes.
func bigPDF(line string, pages, size int) []byte { return bigDoc(line, pages, size).Bytes() }

func bigDoc(line string, pages, size int) pdfgen.Doc {
	b := []byte("BT /F1 11 Tf 50 800 Td (" + line + ") Tj ET\n%")
	for range size * 95 / 100 / pages {
		c := byte(rand.IntN(256))
		if c == '\n' || c == '\r' { // would end the comment
			c = '%'
		}
		b = append(b, c)
	}
	return pdfgen.Doc{Pages: make([]string, pages), Drawing: b}
}

// pdf has the given pages and the marker in its title. Page text is compressed
// inside a PDF and the title is not: only by the title does ctl.sh scan
// recognise a file that was left somewhere.
func (t *suite) pdf(doc pdfgen.Doc) []byte {
	doc.Title = t.personal
	return doc.Bytes()
}

func (t *suite) numbered(pages int) []byte {
	var doc pdfgen.Doc
	for i := range pages {
		doc.Pages = append(doc.Pages, fmt.Sprintf("%s page %d", t.personal, i+1))
	}
	return t.pdf(doc)
}

type parsed struct {
	Text      string
	Pages     int
	Truncated bool
}

func (t *suite) parse(file []byte) (parsed, int, error) {
	var p parsed
	_, _, res, err := t.call("file-parse", fileBody(t.personal+".pdf", file), nil)
	if err != nil {
		return p, 0, err
	}
	err = json.Unmarshal(res.opened["output"], &p)
	return p, res.units, err
}

// parses is a file that must be read: with this many pages and units, and the
// marker in the text.
func (t *suite) parses(name string, file []byte, pages, units int, truncated bool) {
	t.test(name, func() error {
		if len(file) > maxFile {
			return fmt.Errorf("the test file has %d bytes", len(file))
		}
		p, got, err := t.parse(file)
		if err != nil {
			return err
		}
		if p.Pages != pages || got != units || p.Truncated != truncated || len(p.Text) > 200_000 || !t.leaks(p.Text) {
			return fmt.Errorf("pages=%d units=%d truncated=%t, %d bytes of text, marker in it %t; want %d %d %t",
				p.Pages, got, p.Truncated, len(p.Text), t.leaks(p.Text), pages, units, truncated)
		}
		return t.backendCalls(0) // a file never goes to Exa
	})
}

func (t *suite) fileParse() {
	const tool = "file-parse"
	t.protocol(tool, fileBody(t.personal+".pdf", t.numbered(2)))

	t.parses("file-parse: a PDF of 3 pages: 3 units", t.numbered(3), 3, 3, false)
	t.parses("file-parse: a text file: 1 unit", []byte(t.personal+" 你好\n"), 1, 1, false)
	t.parses("file-parse: 205 pages: 200 units, truncated", t.numbered(205), 205, 200, true)
	t.test("file-parse: too much text: cut at 200,000 bytes, whole characters", func() error {
		// Of 3-byte characters after a prefix that puts byte 200,000 inside one.
		prefix := t.personal
		for (200_000-len(prefix))%3 == 0 {
			prefix += "x"
		}
		p, units, err := t.parse([]byte(prefix + strings.Repeat("文", 70_000)))
		if err != nil {
			return err
		}
		if want := 200_000 - (200_000-len(prefix))%3; len(p.Text) != want || strings.Contains(p.Text, "\uFFFD") || !p.Truncated || units != 1 {
			return fmt.Errorf("%d bytes of text, want %d, truncated=%t units=%d, broken character %t", len(p.Text), want, p.Truncated, units, strings.Contains(p.Text, "\uFFFD"))
		}
		return nil
	})
	t.parses("file-parse: a PDF of almost 7 MiB", t.pdf(bigDoc(t.personal, 10, maxFile-200_000)), 10, 10, false)

	whole := t.numbered(2)
	for _, bad := range []struct {
		what string
		file []byte
		code string
	}{
		{"a damaged PDF", append([]byte("%PDF-1.4\n"), whole[len(whole)*2/3:]...)[:200], "file_parse_failed"},
		{"a PDF with a password", pdfgen.Doc{Pages: []string{t.personal}, Encrypt: true, UserPassword: "u", Permissions: -4}.Bytes(), "file_parse_failed"},
		{"a scan", pdfgen.Scan(), "file_parse_failed"},
		{"a picture", append([]byte("\x89PNG\r\n\x1a\n\x00"), t.personal...), "unsupported_file_type"},
		{"a file above 7 MiB", []byte(strings.Repeat("a", maxFile+1)), "invalid_tool_input"},
	} {
		t.fails("file-parse: "+bad.what+": 400 "+bad.code, "ok", tool, fileBody(t.personal, bad.file), 400, bad.code, 0)
	}

	t.test("file-parse: no turn within 5 s: 429 tool_busy", func() error { return t.busy() })
}

// busy fills file-parser's four slots with files that take longer than the 5
// seconds a fifth one waits.
func (t *suite) busy() error {
	ctx, cancel := context.WithCancel(t.ctx)
	defer cancel() // file-parser stops when the caller leaves
	slow := fileBody("slow.pdf", pdfgen.Slow(3_000_000))
	early := make(chan string, 4)
	for range 4 {
		s, err := t.c.seal(t.c.encPub, "file-parse", slow)
		if err != nil {
			return err
		}
		t.runs++
		go func() {
			r, err := t.c.post(ctx, s, nil)
			if err != nil {
				early <- "a slow file: request failed"
				return
			}
			early <- fmt.Sprintf("a slow file: status %d", r.status)
		}()
	}
	time.Sleep(time.Second)
	start := time.Now()
	_, r, err := t.send("file-parse", fileBody(t.personal, t.numbered(1)), nil)
	if err != nil {
		return err
	}
	took := time.Since(start)
	select {
	case msg := <-early:
		return errors.New("the slots were not full: " + msg)
	default:
	}
	if err := t.refused(r, 429, "tool_busy"); err != nil {
		return err
	}
	if got := r.header.Get("ZG-Failure-Source"); got != "upstream" {
		return fmt.Errorf("ZG-Failure-Source is %q, want upstream", got)
	}
	if took < 4*time.Second {
		return fmt.Errorf("refused after %v, without waiting 5 s", took)
	}
	// The other tools do not wait for it.
	start = time.Now()
	if _, _, _, err := t.search(toolBody(t.kept+" weather"), nil); err != nil {
		return fmt.Errorf("a search meanwhile: %w", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		return fmt.Errorf("a search meanwhile took %v", took)
	}
	return nil
}

// degraded is run while file-parser is stopped: only PDFs may fail.
func (c *client) degraded(ctx context.Context) error {
	t, err := c.newSuite(ctx)
	if err != nil {
		return err
	}
	t.test("no file-parser: a search works", func() error {
		_, _, res, err := t.search(toolBody(t.kept+" weather"), nil)
		if err == nil && (res.units != 1 || len(res.out.Results) == 0) {
			err = fmt.Errorf("units=%d results=%d", res.units, len(res.out.Results))
		}
		return err
	})
	t.test("no file-parser: a page works", func() error {
		p, units, err := t.fetch("https://example.com/" + t.kept)
		if err == nil && (units != 1 || p.Text == "") {
			err = fmt.Errorf("units=%d, text %d bytes", units, len(p.Text))
		}
		return err
	})
	t.parses("no file-parser: a text file works", []byte(t.personal), 1, 1, false)
	t.fails("no file-parser: a PDF: 502 tool_backend_failed", "ok", "file-parse", fileBody(t.personal, t.numbered(1)), 502, "tool_backend_failed", 0)
	return t.done()
}

// parseOnce checks that file-parser is reachable, for after a restart.
func (c *client) parseOnce(ctx context.Context) error {
	t, err := c.newSuite(ctx)
	if err != nil {
		return err
	}
	t.parses("a PDF of 2 pages", t.numbered(2), 2, 2, false)
	return t.done()
}
