package pdftext

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/pdfgen"
)

const sentence = "This page has more than enough text."

func parseScans(p *Parser, file []byte, limit int) (Result, Scans, error) {
	return p.ParseScans(context.Background(), 0, limit, func(time.Time) io.Reader { return bytes.NewReader(file) })
}

// brief lists scans as "<page>" or "<page>:<missing>", after checking the pictures.
func brief(t *testing.T, scans []Scan) string {
	t.Helper()
	var res []string
	for _, s := range scans {
		item := fmt.Sprint(s.Page)
		if s.Missing != "" {
			item += ":" + s.Missing
		}
		if (len(s.JPEG) == 0) != (s.Missing != "") {
			t.Errorf("page %d: %d bytes, missing %q", s.Page, len(s.JPEG), s.Missing)
		}
		if s.JPEG != nil {
			if c, err := jpeg.DecodeConfig(bytes.NewReader(s.JPEG)); err != nil || max(c.Width, c.Height) != scanSide && (c.Width != scanSide+1 || c.Height != scanSide) {
				t.Errorf("page %d: %dx%d, %v", s.Page, c.Width, c.Height, err)
			}
		}
		res = append(res, item)
	}
	return strings.Join(res, " ")
}

func TestScans(t *testing.T) {
	// A picture of 3 by 5 inches with a few words.
	const card = "q 216 0 0 360 0 0 cm\nBI /W 2 /H 2 /BPC 8 /CS /G ID \x00\xff\xff\x00 EI Q\nBT /F1 12 Tf 20 20 Td (No 17) Tj ET"
	p := newParser(t, 30*time.Second)
	all := func(n int) (pages []int) {
		for i := range n {
			pages = append(pages, i+1)
		}
		return pages
	}
	three := pdfgen.Doc{Pages: []string{"", sentence, ""}, Scanned: []int{1, 3}}.Bytes()
	for _, c := range []struct {
		name  string
		file  []byte
		limit int
		want  string
	}{
		{"only text", pdfgen.Text(sentence, sentence), 10, ""},
		{"scan", pdfgen.Scan(), 10, "1"},
		{"between text and blank pages", pdfgen.Doc{Pages: []string{sentence, "", "", sentence}, Scanned: []int{3}}.Bytes(), 10, "3"},
		{"text on top of a picture", pdfgen.Doc{Pages: []string{sentence}, Scanned: []int{1}}.Bytes(), 10, ""},
		{"page number on top of a picture", pdfgen.Doc{Pages: []string{"Page 1"}, Scanned: []int{1}}.Bytes(), 10, "1"},
		{"more than the limit", pdfgen.Doc{Pages: make([]string, 12), Scanned: all(12)}.Bytes(), 10, "1 2 3 4 5 6 7 8 9 10 11:limit 12:limit"},
		{"none wanted", pdfgen.Doc{Pages: []string{sentence, ""}, Scanned: []int{2}}.Bytes(), 0, "2:limit"},
		{"only scans, none wanted", pdfgen.Scan(), 0, "1:limit"},
		{"title", pdfgen.Doc{Pages: []string{"Chapter 3", sentence}, Lined: []int{1}}.Bytes(), 10, ""},
		{"blank page, none wanted", pdfgen.Doc{Pages: []string{sentence, "", ""}, Lined: []int{3}}.Bytes(), 0, "3:limit"},
		{"yellow", pdfgen.Doc{Pages: []string{""}, Drawing: []byte("1 1 0 rg 50 400 400 20 re f")}.Bytes(), 10, "1"},
		{"lines without text", pdfgen.Doc{Pages: []string{""}, Lined: []int{1}}.Bytes(), 10, "1"},
		{"page number on top of strips", pdfgen.Doc{Pages: []string{"Page 1"}, Scanned: []int{1}, Strips: true}.Bytes(), 10, "1"},
		{"page number, none wanted", pdfgen.Doc{Pages: []string{"Page 1"}, Scanned: []int{1}}.Bytes(), 0, "1:limit"},
		{"not asked", pdfgen.Doc{Pages: []string{sentence, ""}, Scanned: []int{2}}.Bytes(), -1, ""},
		{"pages without text go first", pdfgen.Doc{Pages: []string{"Page 1", "", "Page 3"}, Scanned: all(3)}.Bytes(), 1, "1:limit 2 3:limit"},
		{"letters without a meaning", pdfgen.Doc{Pages: []string{strings.Repeat("B", 30)}, Scanned: []int{1}, ToUnicode: "E000"}.Bytes(), 10, "1"},
		// The image has no fonts: text in a font that the file lacks is not drawn.
		{"nothing to see", pdfgen.Doc{Pages: []string{"Page 1", strings.Repeat("B", 30)}, ToUnicode: "E000"}.Bytes(), 10, ""},
		{"long page", pdfgen.Doc{Pages: []string{""}, Scanned: []int{1}, MediaBox: "0 0 600 3800"}.Bytes(), 10, "1"},
		{"too long to read", pdfgen.Doc{Pages: []string{sentence, ""}, Scanned: []int{2}, MediaBox: "0 0 600 3900"}.Bytes(), 10, "2:failed"},
		{"huge page", pdfgen.Doc{Pages: []string{""}, Scanned: []int{1}, MediaBox: "0 0 14400 14400"}.Bytes(), 10, "1"},
		{"square page", pdfgen.Doc{Pages: []string{""}, Scanned: []int{1}, MediaBox: "0 0 432 432"}.Bytes(), 10, "1"},
		{"blank square page", pdfgen.Doc{Pages: []string{sentence, ""}, MediaBox: "0 0 864 864"}.Bytes(), 10, ""},
		{"broken picture", pdfgen.Doc{Pages: []string{sentence, "", "Page 3"}, Broken: []int{2, 3}}.Bytes(), 10, "2:failed 3:failed"},
		{"broken picture, but not all of the page", pdfgen.Doc{Pages: []string{sentence, "Page 2"}, Broken: []int{2}, Lined: []int{2}}.Bytes(), 10, "2"},
		{"card with a number", pdfgen.Doc{Pages: []string{""}, MediaBox: "0 0 216 360", Drawing: []byte(card)}.Bytes(), 10, "1"},
		{"small picture on a large page", pdfgen.Doc{Pages: []string{""}, Drawing: []byte(card)}.Bytes(), 10, ""},
		{"narrow, but blank", pdfgen.Doc{Pages: []string{sentence, ""}, MediaBox: "0 0 600 3900"}.Bytes(), 10, ""},
		{"small picture that is lost", pdfgen.Doc{Pages: []string{sentence, ""}, Lost: []int{2}}.Bytes(), 10, "2:failed"},
		{"small picture that is lost, none wanted", pdfgen.Doc{Pages: []string{sentence, ""}, Lost: []int{2}}.Bytes(), 0, "2:limit"},
		{"white picture", pdfgen.Doc{Pages: []string{sentence, ""}, White: []int{2}}.Bytes(), 10, "2:failed"},
		{"white picture, none wanted", pdfgen.Doc{Pages: []string{sentence, ""}, White: []int{2}}.Bytes(), 0, "2:limit"},
		{"a missing page moves the others", bytes.Replace(three, []byte("/Kids [8 0 R"), []byte("/Kids [90 0 R"), 1), 10, ""},
	} {
		_, scans, err := parseScans(p, c.file, c.limit)
		if got := brief(t, scans.List); err != nil || got != c.want {
			t.Errorf("%s: %q, %v, want %q", c.name, got, err, c.want)
		}
	}
	for _, limit := range []int{0, 10} {
		if res, scans, err := parseScans(p, pdfgen.Text("", ""), limit); err != ErrNoText || scans.List != nil || res != (Result{}) {
			t.Errorf("blank, %d wanted: %+v, %d scans, %v", limit, res, len(scans.List), err)
		}
	}
}

// TestDraw checks the limits of one picture, and that a page that fails is only
// missing.
func TestDraw(t *testing.T) {
	newParser(t, 0)
	path, err := save(bytes.NewReader(pdfgen.Scan()))
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	pic := draw(context.Background(), path, 1, maxScans)
	size := len(pic.jpeg)
	if size == 0 || pic.blank || pic.missing != "" {
		t.Fatalf("%d bytes, %+v", size, pic)
	}
	if p := draw(context.Background(), path, 1, size); p.missing != "" {
		t.Errorf("exactly enough room: %q", p.missing)
	}
	if p := draw(context.Background(), path, 1, size-1); p.missing != TooLarge || p.jpeg != nil {
		t.Errorf("a byte short: %q", p.missing)
	}
	if p := draw(context.Background(), path+"x", 1, maxScans); p.missing != Failed {
		t.Errorf("no file: %q", p.missing)
	}
	if areas, listed := pictureAreas(context.Background(), path); listed != MaxPages || len(areas) != 1 {
		t.Errorf("areas %v up to page %d", areas, listed)
	}
	if areas, listed := pictureAreas(context.Background(), path+"x"); listed != 0 || len(areas) != 0 {
		t.Errorf("no file: areas %v up to page %d", areas, listed)
	}
	over, stop := context.WithCancel(context.Background())
	stop()
	if got := scans(over, path, "\f", 10); len(got.List) != 1 || got.List[0].Missing != Failed {
		t.Errorf("time is up: %+v", got)
	}
}

// TestDrawing checks that a picture is gray and shows only the visible part of
// the page: here the left half, without the line on the right.
func TestDrawing(t *testing.T) {
	newParser(t, 0)
	path, err := save(bytes.NewReader(pdfgen.Doc{Pages: []string{""}, MediaBox: "0 0 600 600] /CropBox [0 0 300 600",
		Drawing: []byte("1 0 0 rg 50 100 200 200 re f 0 g 400 100 100 400 re f")}.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	img, err := jpeg.Decode(bytes.NewReader(draw(context.Background(), path, 1, maxScan).jpeg))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != scanSide/2 || b.Dy() != scanSide {
		t.Errorf("%dx%d", b.Dx(), b.Dy())
	}
	// In the middle of the red square.
	r, g, b, _ := img.At(scanSide/4, scanSide*2/3).RGBA()
	if max(r, g, b)-min(r, g, b) > 0x400 || r > 0xc000 {
		t.Errorf("not gray: %x %x %x", r, g, b)
	}
}

// TestDrawingIsSlow checks that a page that takes too long leaves no process.
func TestDrawingIsSlow(t *testing.T) {
	newParser(t, 0)
	path, err := save(bytes.NewReader(pdfgen.Slow(3_000_000)))
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	ctx, stop := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer stop()
	start := time.Now()
	if p := draw(ctx, path, 1, maxScan); p.jpeg != nil || p.missing != Failed || time.Since(start) > 2*time.Second {
		t.Errorf("%d bytes, %q after %v", len(p.jpeg), p.missing, time.Since(start))
	}
}

func TestChoose(t *testing.T) {
	type try struct{ page, room int }
	run := func(pages []string, c chooser, size int) (string, []try) {
		var tries []try
		c.draw = func(page, room int) picture {
			tries = append(tries, try{page, room})
			if size > room {
				return picture{missing: TooLarge}
			}
			return picture{jpeg: make([]byte, size)}
		}
		if c.blank == nil {
			c.blank = func(int) bool { return false }
		}
		return brief2(c.choose(pages)), tries
	}
	empty := slices.Repeat([]string{"\f"}, 8)
	// Three pictures of 1 MiB fit, the fourth finds only half the room, and the
	// others are not even drawn.
	got, tries := run(empty, chooser{limit: 10, listed: 200}, maxScan)
	if got != "1 2 3 4:limit 5:limit 6:limit 7:limit 8:limit" || len(tries) != 4 || tries[0].room != maxScan || tries[3] != (try{4, maxScans - 3*maxScan}) {
		t.Errorf("full: %s, %v", got, tries)
	}
	// A picture that is too large by itself does not stop the others.
	if got, tries := run(empty, chooser{limit: 10, listed: 200}, maxScan+1); !strings.HasPrefix(got, "1:too_large 2:too_large") || len(tries) != 8 {
		t.Errorf("too large: %s, %v", got, tries)
	}
	pages := []string{"Page 1\f", "Page 2\f", "\ue000\f", "Page 4\f"}
	areas := map[int]float64{1: largePicture - .1, 2: largePicture}
	sizes := map[int]float64{1: 97}
	if got, _ := run(pages, chooser{limit: 10, areas: areas, sizes: sizes, listed: 200}, 1); got != "2 3g" {
		t.Errorf("sizes: %s", got)
	}
	// What is not known to be a title may be a scan.
	if got, _ := run(pages, chooser{limit: 10, areas: areas, sizes: sizes, listed: 3}, 1); got != "2 3g 4" {
		t.Errorf("sizes not known: %s", got)
	}
	// Without a picture, only a page without large pictures can be blank.
	blank := chooser{areas: map[int]float64{2: largePicture}, listed: 3, blank: func(int) bool { return true }}
	if got, _ := run(empty[:4], blank, 1); got != "2:limit 4:limit" {
		t.Errorf("blank: %s", got)
	}
}

func TestLarge(t *testing.T) {
	c := chooser{
		listed: 5,
		areas:  map[int]float64{1: largePicture, 2: 15, 3: 15, 4: 0, 5: 1},
		sizes:  map[int]float64{1: 97, 2: 30, 3: 30.1, 4: 97},
	}
	// Page 4 has no picture, the size of page 5 is not known, and page 6 is not
	// listed.
	for page, want := range map[int]bool{1: true, 2: true, 3: false, 4: false, 5: true, 6: true} {
		if got := c.large(page); got != want {
			t.Errorf("page %d: %t", page, got)
		}
	}
}

func TestParseSizes(t *testing.T) {
	l := &pageLines{}
	l.Write([]byte("Title: x\nPage    3 size:  1 x 1 pts\nPages:           3\nEncrypted:       no\n" +
		"Page    1 size:  595.28 x 841.89 pts (A4)\nPage    1 rot:   0\nPage    2 size:  216 x 360 pts\nPage    2 rot:   90\nPage    3 size:  595 x 842 pts\n"))
	got := parseSizes(l.lines)
	if len(got) != 3 || got[1] < 96 || got[1] > 97 || got[2] != 15 || got[3] != 0 {
		t.Errorf("%v", got)
	}
}

// TestBlankCheckIsSlow checks that looking for blank pages does not take the
// time that the file has.
func TestBlankCheckIsSlow(t *testing.T) {
	newParser(t, 0)
	path, err := save(bytes.NewReader(pdfgen.Doc{Pages: make([]string, 8), Drawing: bytes.Repeat([]byte("50 400 400 20 re f\n"), 2_000_000)}.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	start := time.Now()
	got := scans(context.Background(), path, strings.Repeat("\f", 8), 0)
	// Listing the pictures and the sizes can take drawLimit each.
	if d := time.Since(start); len(got.List) != 8 || d > checkLimit+2*drawLimit+2*time.Second {
		t.Errorf("%d pages after %v", len(got.List), d)
	}
}

func TestBlankIsLoss(t *testing.T) {
	c := chooser{listed: 9, areas: map[int]float64{1: 1, 2: .9, 4: 20}, sizes: map[int]float64{1: 97, 2: 97, 4: 97}}
	for s, want := range map[*Scan]bool{
		{Page: 1}: true, {Page: 1, Garbled: true}: false, {Page: 2}: false, {Page: 3}: false,
		{Page: 4, Garbled: true}: true, {Page: 10, Garbled: true}: true,
	} {
		if got := c.blankIsLoss(*s); got != want {
			t.Errorf("%+v: %t", *s, got)
		}
	}
}

func TestPageSizes(t *testing.T) {
	newParser(t, 0)
	path, err := save(bytes.NewReader(pdfgen.Numbered("x", 201)))
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	got := pageSizes(context.Background(), path)
	if len(got) != MaxPages || got[1] < 96 || got[MaxPages] < 96 {
		t.Errorf("%d pages, the last with %v", len(got), got[MaxPages])
	}
}

func TestNothing(t *testing.T) {
	garbled := Scan{Page: 1, Garbled: true, Missing: Failed}
	for _, c := range []struct {
		text  string
		scans []Scan
		want  bool
	}{
		{"\f\f", nil, true},
		{"a\f", nil, false},
		{"\f", []Scan{{Page: 1, Missing: Failed}}, true},
		{"\f", []Scan{{Page: 1, Missing: OverLimit}}, false},
		{"\f", []Scan{{Page: 1}}, false},
		{"@\f", []Scan{garbled}, true},
		{"@\fa\f", []Scan{garbled}, false},
		{"@\f\f@\f", []Scan{garbled}, true}, // the third page was not looked at
	} {
		if got := nothing(c.text, Scans{2, c.scans}); got != c.want {
			t.Errorf("%q, %v: %t", c.text, c.scans, got)
		}
	}
}

// brief2 is brief for scans that hold no real pictures. "g" stands for garbled.
func brief2(scans []Scan) string {
	var res []string
	for _, s := range scans {
		item := fmt.Sprint(s.Page)
		if s.Garbled {
			item += "g"
		}
		if s.Missing != "" {
			item += ":" + s.Missing
		}
		res = append(res, item)
	}
	return strings.Join(res, " ")
}

func TestPagesShown(t *testing.T) {
	for _, c := range []struct {
		text string
		want int
	}{
		{"", 0},
		{"a\f\fb\f", 3},
		{"a\fb", 2}, // the second page was cut
		{strings.Repeat("x", MaxShown) + "\fb", 1},
		{strings.Repeat("x", MaxShown-1) + " \n\f\f", 2},
		{strings.Repeat("x", MaxShown) + "\f\f", 1},
		{strings.Repeat("\ue000", MaxShown) + "\f\f", 1}, // not returned, but it takes room
	} {
		if got := pagesShown(c.text); len(got) != c.want {
			t.Errorf("%d bytes: %d pages, want %d", len(c.text), len(got), c.want)
		}
	}
}

func TestParseAreas(t *testing.T) {
	got := parseAreas(`page   num  type   width height color comp bpc  enc interp  object ID x-ppi y-ppi size ratio
--------------------------------------------------------------------------------------------
   1     0 image    1654  2338  gray    1   1  ccitt  no         3  0   200   200 34.1K 7.2%
   1     1 smask    1654  2338  gray    1   8  image  no         4  0   200   200 34.1K 7.2%
   2     2 image     200   400  rgb     3   8  image  no   [inline]     100   200 1B 1%
   1     5 mask     1654  2338  -       1   1  image  no         4  0   200   200 34.1K 7.2%
   2     3 stencil   200   400  -       1   1  image  no         5  0   100   200 1B 1%
   3     4 image     200   400  rgb     3   8  image  no         6  0     0     0 1B 1%
`)
	if len(got) != 2 || got[1] < 96 || got[1] > 97 || got[2] != 8 {
		t.Errorf("%v", got)
	}
}

func TestKindOf(t *testing.T) {
	for page, want := range map[string]pageKind{
		"":                              unreadable,
		" \n\t\f":                       unreadable,
		"Page 1\n\f":                    sparse,
		strings.Repeat("字", fewChars-1): sparse,
		strings.Repeat("字 ", fewChars):  readable,
		"\ue000\ue001\ue002":            unreadable,
		strings.Repeat("a", 70) + strings.Repeat("\ufffd", 30): readable,
		strings.Repeat("a", 69) + strings.Repeat("\ufffd", 31): unreadable,
	} {
		if got := kindOf(page); got != want {
			t.Errorf("%q: %d, want %d", page, got, want)
		}
	}
}

func TestIsBlank(t *testing.T) {
	for _, c := range []struct {
		name  string
		paper uint8
		ink   int // pixels
		want  bool
	}{
		{"white", 253, 0, true},
		{"gray", 200, 0, true},
		{"black", 0, 0, true},
		{"a speck", 250, 4, true},
		{"a dot", 250, 20, false},
	} {
		img := image.NewGray(image.Rect(0, 0, 1000, 1000))
		for i := range img.Pix {
			img.Pix[i] = c.paper + uint8(i%3)
			if i < c.ink {
				img.Pix[i] = 60
			}
		}
		if got := isBlank(img.Pix, img.Stride, img.Rect); got != c.want {
			t.Errorf("%s: %t", c.name, got)
		}
	}
}
