package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/pdfgen"
)

// parts is the answer to a PDF that was sent with ocr_pages.
type parts struct {
	Pages     int
	Truncated bool
	Text      *string
	Parts     []struct {
		Page    int
		Text    string
		Image   []byte
		Missing string
	}
}

func ocrBody(name string, file []byte, pages any) string {
	b, _ := json.Marshal(map[string]any{"filename": name, "file_data": base64.StdEncoding.EncodeToString(file), "ocr_pages": pages})
	return string(b)
}

func (t *suite) parseOCR(file []byte, pages any) (parts, int, error) {
	_, _, res, err := t.call("file-parse", ocrBody(t.personal+".pdf", file, pages), nil)
	if err != nil {
		return parts{}, 0, err
	}
	p, err := partsOf(res)
	return p, res.units, err
}

func partsOf(res *result) (p parts, err error) {
	return p, json.Unmarshal(res.opened["output"], &p)
}

// answer is what a file must come back as.
type answer struct {
	// shape has an item for each page: "1:text 2:line 3:text+filled 5:limit".
	// "line" and "filled" are pictures, told apart by how much of them is dark,
	// so that a picture on the wrong page is noticed.
	shape string
	texts []string
	pages int
	units int
}

func (a answer) check(p parts, units int) error {
	var shape, texts []string
	for _, x := range p.Parts {
		var has []string
		if x.Text != "" {
			has, texts = append(has, "text"), append(texts, x.Text)
		}
		if len(x.Image) > 0 {
			kind, err := look(x.Image)
			if err != nil {
				return fmt.Errorf("page %d: %w", x.Page, err)
			}
			has = append(has, kind)
		}
		if x.Missing != "" {
			has = append(has, x.Missing)
		}
		shape = append(shape, fmt.Sprintf("%d:%s", x.Page, strings.Join(has, "+")))
	}
	if got := strings.Join(shape, " "); got != a.shape || units != a.units || p.Pages != a.pages || p.Truncated || p.Text != nil {
		return fmt.Errorf("got %q, pages=%d units=%d truncated=%t, one text %t; want %q, %d, %d", got, p.Pages, units, p.Truncated, p.Text != nil, a.shape, a.pages, a.units)
	}
	if !slices.Equal(texts, a.texts) {
		return errors.New("a page has another text")
	}
	return nil
}

// look checks that a picture is a gray JPEG of the promised size with something
// on it, and says whether that is a line or more.
func look(picture []byte) (string, error) {
	im, err := jpeg.Decode(bytes.NewReader(picture))
	if err != nil {
		return "", err
	}
	b := im.Bounds()
	// poppler rounds a side of some square pages up.
	if max(b.Dx(), b.Dy()) != 1280 && (b.Dx() != 1281 || b.Dy() != 1280) {
		return "", fmt.Errorf("%dx%d", b.Dx(), b.Dy())
	}
	dark, light, all := 0, 0, 0
	for y := b.Min.Y; y < b.Max.Y; y += 3 {
		for x := b.Min.X; x < b.Max.X; x += 3 {
			// Gray comes as a JPEG of three equal channels.
			r, g, bl, _ := im.At(x, y).RGBA()
			if max(r, g, bl)-min(r, g, bl) > 0x300 {
				return "", errors.New("not gray")
			}
			all++
			switch v := g >> 8; {
			case v < 100:
				dark++
			case v > 180:
				light++
			}
		}
	}
	switch {
	case dark*200 < all || light*200 < all:
		return "", fmt.Errorf("nothing on it: %d dark and %d light of %d", dark, light, all)
	case dark*20 < all:
		return "line", nil
	}
	return "filled", nil
}

// noisy has ten pages that are pictures of coarse noise, always the same. Drawn,
// one takes about as much as the scan of a dense page.
func (t *suite) noisy() []byte {
	const w, h = 265, 376
	r := rand.New(rand.NewPCG(1, 2))
	b := fmt.Appendf(nil, "q 595 0 0 842 0 0 cm\nBI /W %d /H %d /BPC 8 /CS /G /F /AHx ID ", w, h)
	for range w * h {
		b = fmt.Appendf(b, "%02x", r.IntN(256))
	}
	return t.pdf(pdfgen.Doc{Pages: make([]string, 10), Drawing: append(b, "> EI Q"...)})
}

// scanned is a PDF that must come back page by page.
func (t *suite) scanned(name string, file []byte, wanted int, want answer) {
	t.test("file-parse, ocr_pages: "+name, func() error {
		p, units, err := t.parseOCR(file, wanted)
		if err != nil {
			return err
		}
		if err := want.check(p, units); err != nil {
			return err
		}
		return t.backendCalls(0)
	})
}

// scans runs the cases of ocr_pages and of files that lie about their pages.
func (t *suite) scans() {
	const tool = "file-parse"
	first, fifth := t.personal+" the first page, of ordinary text", t.personal+" the fifth page, of ordinary text"
	mixed := t.pdf(pdfgen.Doc{Pages: []string{first, "", "3", "", fifth}, Lined: []int{2}, Scanned: []int{3}})
	texts := []string{first, "3", fifth}
	t.scanned("text, scan, scan with a number, blank, text: 2 units", mixed, 10, answer{"1:text 2:line 3:text+filled 5:text", texts, 5, 2})
	t.scanned("one picture: pages without text first", mixed, 1, answer{"1:text 2:line 3:text+limit 5:text", texts, 5, 2})
	t.scanned("0 only names the scans", mixed, 0, answer{"1:text 2:limit 3:text+limit 5:text", texts, 5, 2})
	t.parses("file-parse: the same file without ocr_pages: one text, 5 units", mixed, 5, 5, false)

	twelve := t.pdf(pdfgen.Doc{Pages: make([]string, 12), Scanned: []int{1, 3, 4, 7, 9, 10, 11}, Lined: []int{2, 5, 6, 8, 12}})
	ten := answer{"1:filled 2:line 3:filled 4:filled 5:line 6:line 7:filled 8:line 9:filled 10:filled 11:limit 12:limit", nil, 12, 0}
	t.scanned("12 scans: 10 pictures, 0 units", twelve, 10, ten)
	t.scanned("a square page in red: gray", t.pdf(pdfgen.Doc{Pages: []string{""}, MediaBox: "0 0 864 864", Drawing: []byte("1 0 0 rg 50 50 500 500 re f")}), 10, answer{"1:filled", nil, 1, 0})
	t.scanned("a picture that cannot be decoded", t.pdf(pdfgen.Doc{Pages: []string{first, ""}, Broken: []int{2}}), 10, answer{"1:text 2:failed", []string{first}, 2, 1})

	// The most that pictures may take is 3.5 MiB, or 4.7 MiB in base64, and all
	// of the way back must let that through: here over 4 MiB in base64.
	noisy := t.noisy()
	noise := answer{"1:filled 2:filled 3:filled 4:filled 5:filled 6:filled 7:filled 8:filled 9:filled 10:filled", nil, 10, 0}
	t.test("file-parse, ocr_pages: 10 pages of over 3 MiB in all", func() error {
		p, units, err := t.parseOCR(noisy, 10)
		if err != nil {
			return err
		}
		if err := noise.check(p, units); err != nil {
			return err
		}
		size := 0
		for _, x := range p.Parts {
			size += len(x.Image)
		}
		if size < 3<<20 {
			return fmt.Errorf("the pictures have only %d bytes", size)
		}
		// Pictures do not hold the marker. For ctl.sh scan, a piece of one as
		// it is in the answer: whole groups of base64 from its middle.
		picture := p.Parts[0].Image
		if err := record("markers", base64.StdEncoding.EncodeToString(picture[len(picture)/6*3:][:36])); err != nil {
			return err
		}
		return t.backendCalls(0)
	})

	t.test("file-parse, ocr_pages: a text file is answered as without", func() error {
		p, units, err := t.parseOCR([]byte(t.personal+" 你好\n"), 10)
		if err == nil && (p.Text == nil || !t.leaks(*p.Text) || p.Parts != nil || p.Pages != 1 || p.Truncated || units != 1) {
			err = fmt.Errorf("one text %t, %d parts, pages=%d truncated=%t units=%d", p.Text != nil, len(p.Parts), p.Pages, p.Truncated, units)
		}
		return err
	})
	for _, bad := range []any{11, -1, 1.5, "10"} {
		t.fails(fmt.Sprintf("file-parse, ocr_pages: %#v: 400 invalid_tool_input", bad), "ok", tool, ocrBody(t.personal, mixed, bad), 400, "invalid_tool_input", 0)
	}
	t.fails("file-parse, ocr_pages: only a broken picture: 400", "ok", tool, ocrBody(t.personal, t.pdf(pdfgen.Doc{Pages: []string{""}, Broken: []int{1}}), 10), 400, "file_parse_failed", 0)

	liar := pdfgen.Doc{Pages: make([]string, 200), Subtype: "PDF/X-1a\nPages: 1"}
	for i := range liar.Pages {
		liar.Pages[i] = first
	}
	t.fails("file-parse: 200 pages that claim to be 1: 400", "ok", tool, fileBody(t.personal, t.pdf(liar)), 400, "file_parse_failed", 0)
	t.fails("file-parse, ocr_pages: 200 pages that claim to be 1: 400", "ok", tool, ocrBody(t.personal, t.pdf(liar), 10), 400, "file_parse_failed", 0)

	t.test("file-parse, ocr_pages: four at once, searches meanwhile", func() error {
		return t.scansAtOnce(map[*answer][]byte{&noise: noisy, &ten: twelve})
	})
}

// scansAtOnce sends each of two files twice, as many as file-parser reads at a
// time. No page may be missing, and a search must not wait for them.
func (t *suite) scansAtOnce(files map[*answer][]byte) error {
	done := make(chan error, 2*len(files))
	for want, file := range files {
		for range 2 {
			s, err := t.c.seal(t.c.encPub, "file-parse", ocrBody(t.personal+".pdf", file, 10))
			if err != nil {
				return err
			}
			t.runs++
			go func() { done <- t.answered(s, want) }()
		}
	}
	var errs []error
	for left := cap(done); left > 0; {
		start := time.Now()
		if _, _, _, err := t.search(toolBody(t.kept+" weather"), nil); err != nil {
			errs = append(errs, fmt.Errorf("a search meanwhile: %w", err))
		} else if took := time.Since(start); took > 2*time.Second {
			errs = append(errs, fmt.Errorf("a search meanwhile took %v", took))
		}
		for wait := time.After(100 * time.Millisecond); wait != nil && left > 0; {
			select {
			case err := <-done:
				left, errs = left-1, append(errs, err)
			case <-wait:
				wait = nil
			}
		}
	}
	return errors.Join(errs...)
}

// answered posts a sealed file and checks what comes back.
func (t *suite) answered(s *sealed, want *answer) error {
	r, err := t.c.post(t.ctx, s, nil)
	if err != nil {
		return err
	}
	if t.leaks(string(r.body)) || t.leaks(fmt.Sprint(r.header)) {
		return errors.New("content came back in the clear")
	}
	res, err := t.c.check(t.ctx, s, r)
	if err != nil {
		return err
	}
	p, err := partsOf(res)
	if err != nil {
		return err
	}
	return want.check(p, res.units)
}
