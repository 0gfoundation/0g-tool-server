package pdftext

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	// MaxScans is the most pages of a file that are drawn.
	MaxScans = 10
	// scanSide is the longer side of a picture, in pixels. More does not make
	// Unlimited-OCR read better. It bounds the memory for a page of any size.
	scanSide = 1280
	// minSide is the shorter side from which writing can still be read. It
	// excludes strips over 6.4 times as long as wide.
	minSide = 200
	// maxScan and maxScans bound the pictures, one and all together, in bytes.
	// A sealed answer has to stay below the 8 MiB that the gateway reads: base64
	// twice, plus 200,000 bytes of text that JSON can make six times as long.
	maxScan  = 1 << 20
	maxScans = 7 << 19
	// drawLimit is the time for one page.
	drawLimit = 5 * time.Second
	// fewChars is how much text a page has at least if it is not a scan.
	fewChars = 20
	// largePicture is the size, in square inches, from which the pictures of a
	// page can be its content and not just a logo. A4 has 97.
	largePicture = 20
	// smallPicture is the size from which a picture is more than a mark.
	smallPicture = 1
	// largeShare is that size as a share of the page, for receipts and cards.
	largeShare = 0.5
	// checkLimit is the time for finding out which pages are blank among those
	// that get no picture.
	checkLimit = 5 * time.Second
	// MaxShown is how much text the caller returns, in bytes, without the space
	// at the ends of pages. The pages behind it are not drawn.
	MaxShown = 200_000
)

// Why a page has no picture.
const (
	OverLimit = "limit"     // there are more scans than the caller wants, or than fit
	TooLarge  = "too_large" // the picture takes too many bytes
	Failed    = "failed"    // it could not be drawn in time, is too narrow, or has pictures and looks blank
)

// Scan is a page whose text has to be read from its picture.
type Scan struct {
	Page    int    `json:"page"` // from 1
	JPEG    []byte `json:"jpeg,omitempty"`
	Missing string `json:"missing,omitempty"` // why JPEG is empty
	Garbled bool   `json:"garbled,omitempty"` // the text of the page has no meaning
}

// Scans says which pages have to be read from pictures.
type Scans struct {
	// Checked is how many pages were looked at. The others are behind all the
	// text that the caller returns, and nothing is known about them.
	Checked int
	List    []Scan // ordered by page; blank pages are left out
}

// scans draws up to limit of the pages that are not readable as text, which
// ends every page with a form feed.
func scans(ctx context.Context, path, text string, limit int) Scans {
	pages := pagesShown(text)
	c := chooser{limit: limit}
	if slices.ContainsFunc(pages, func(p string) bool { return kindOf(p) != readable }) {
		c.areas, c.listed = pictureAreas(ctx, path)
		c.sizes = pageSizes(ctx, path)
	}
	c.draw = func(page, room int) picture {
		if ctx.Err() != nil {
			return picture{missing: Failed}
		}
		return draw(ctx, path, page, room)
	}
	check, stop := context.WithCancel(ctx)
	defer stop()
	var once sync.Once
	c.blank = func(page int) bool {
		once.Do(func() { time.AfterFunc(checkLimit, stop) })
		if check.Err() != nil {
			return false
		}
		return draw(check, path, page, maxScan).blank
	}
	return Scans{len(pages), c.choose(pages)}
}

// pagesShown splits the text into pages, up to the one with which the caller has
// all the text that it returns. The last one can be cut: a single large drawing
// can have more text than is kept. The caller counts in the same way, also text
// without a meaning that it leaves out.
func pagesShown(text string) []string {
	pages := strings.SplitAfter(text, "\f")
	if last := len(pages) - 1; pages[last] == "" {
		pages = pages[:last]
	}
	shown := 0
	for i, page := range pages {
		if shown >= MaxShown {
			return pages[:i]
		}
		shown += len(strings.TrimRightFunc(page, unicode.IsSpace))
	}
	return pages
}

// chooser picks the scans among the pages of a file.
type chooser struct {
	limit  int
	areas  map[int]float64 // the size of the pictures on each page
	listed int             // the pages up to this one are complete in areas
	sizes  map[int]float64 // the size of each page, in the same unit
	draw   func(page, room int) picture
	blank  func(page int) bool // whether a page is blank, if that is certain
}

// large reports whether the pictures of a page can be its content. What is not
// known counts as large: a needless picture costs little.
func (c chooser) large(page int) bool {
	area := c.areas[page]
	return page > c.listed || area >= largePicture || area > 0 && area >= largeShare*c.sizes[page]
}

// blankIsLoss reports whether a page that looks blank must have lost something:
// poppler reports success even if it cannot decode a picture, for lack of memory
// for example.
func (c chooser) blankIsLoss(s Scan) bool {
	return c.large(s.Page) || !s.Garbled && c.areas[s.Page] >= smallPicture
}

// choose returns the scans in order, up to limit of them with a picture. Every
// scan is returned, so that no page is missing without a word, and none is
// charged for as text.
func (c chooser) choose(pages []string) []Scan {
	limit, drawn, size := c.limit, 0, 0
	found := make(map[int]Scan)
	// Pages without any text go first: a few words are better than nothing.
	for _, want := range []pageKind{unreadable, sparse} {
		for i, page := range pages {
			s := Scan{Page: i + 1}
			if kindOf(page) != want || want == sparse && !c.large(s.Page) {
				continue // the latter is a title, for example
			}
			s.Garbled = want == unreadable && strings.TrimSpace(page) != ""
			if drawn >= limit {
				if !c.blankIsLoss(s) && c.blank(s.Page) {
					continue
				}
				s.Missing = OverLimit
			} else {
				p := c.draw(s.Page, min(maxScan, maxScans-size))
				if p.blank {
					if !c.blankIsLoss(s) {
						continue
					}
					p = picture{missing: Failed}
				}
				s.JPEG, s.Missing = p.jpeg, p.missing
				switch {
				case s.Missing == "":
					drawn++
					size += len(s.JPEG)
				case s.Missing == TooLarge && maxScans-size < maxScan:
					// It is the room for all that is used up. Do not spend time on
					// drawing the rest.
					s.Missing, limit = OverLimit, drawn
				}
			}
			found[s.Page] = s
		}
	}
	res := make([]Scan, 0, len(found))
	for i := range pages {
		if s, ok := found[i+1]; ok {
			res = append(res, s)
		}
	}
	return res
}

type pageKind int

const (
	readable   pageKind = iota
	sparse              // so little text that the page may be a picture with a stamp or a number
	unreadable          // no text, or text in a font that does not say what its letters mean
)

func kindOf(page string) pageKind {
	chars, bad := 0, 0
	for _, r := range page {
		switch {
		case unicode.IsSpace(r):
			continue
		case r == unicode.ReplacementChar, unicode.In(r, unicode.Co), unicode.IsControl(r):
			bad++
		}
		chars++
	}
	switch {
	case chars == 0 || bad*10 > chars*3:
		return unreadable
	case chars < fewChars:
		return sparse
	}
	return readable
}

// pictureAreas returns the size of the pictures on each page together, in square
// inches: some scanners cut a page into strips. That is complete for the pages
// up to listed. If poppler takes too long or prints too much, the others are not
// known.
func pictureAreas(ctx context.Context, path string) (areas map[int]float64, listed int) {
	ctx, stop := context.WithTimeout(ctx, drawLimit)
	defer stop()
	out := &head{limit: 1 << 20, full: stop}
	err := run(ctx, out, "pdfimages", "-list", "-l", strconv.Itoa(MaxPages), path)
	areas = parseAreas(out.buf.String())
	if err == nil && !out.cut {
		return areas, MaxPages
	}
	for page := range areas {
		listed = max(listed, page-1) // the last one may have more
	}
	return areas, listed
}

func parseAreas(list string) map[int]float64 {
	areas := make(map[int]float64)
	for _, line := range strings.Split(list, "\n") {
		// page num type width height color comp bpc enc interp object ID x-ppi
		// y-ppi size ratio. An inline picture has one word for "object ID".
		f := strings.Fields(line)
		if len(f) < 15 || f[2] == "smask" || f[2] == "mask" { // these belong to another picture
			continue
		}
		page, _ := strconv.Atoi(f[0]) // 0 in the heading, like the others
		w, _ := strconv.ParseFloat(f[3], 64)
		h, _ := strconv.ParseFloat(f[4], 64)
		x, _ := strconv.ParseFloat(f[len(f)-4], 64)
		y, _ := strconv.ParseFloat(f[len(f)-3], 64)
		if x > 0 && y > 0 {
			areas[page] += w / x * (h / y)
		}
	}
	return areas
}

// pageSizes returns the size of each page in square inches. A page is missing
// from it if poppler fails.
func pageSizes(ctx context.Context, path string) map[int]float64 {
	ctx, stop := context.WithTimeout(ctx, drawLimit)
	defer stop()
	out := &pageLines{}
	_ = run(ctx, out, "pdfinfo", "-l", strconv.Itoa(MaxPages), path) // what it printed counts
	return parseSizes(out.lines)
}

// parseSizes reads the lines "Page    1 size:  595 x 842 pts (A4)". If the file
// imitates one, the size of that page is 0, which is not known.
func parseSizes(lines []string) map[int]float64 {
	sizes := make(map[int]float64)
	for _, line := range lines {
		f := strings.Fields(line)
		if len(f) < 6 || f[0] != "Page" || f[2] != "size:" {
			continue
		}
		page, _ := strconv.Atoi(f[1])
		w, _ := strconv.ParseFloat(f[3], 64)
		h, _ := strconv.ParseFloat(f[5], 64)
		if _, twice := sizes[page]; twice {
			w = 0
		}
		sizes[page] = w / 72 * (h / 72)
	}
	return sizes
}

// picture is a page as drawn by poppler.
type picture struct {
	jpeg    []byte
	missing string // why there is no jpeg
	blank   bool
}

// draw returns the picture of a page, if it takes at most room bytes.
func draw(ctx context.Context, path string, page, room int) picture {
	ctx, stop := context.WithTimeout(ctx, drawLimit)
	defer stop()
	out := &head{limit: room, full: stop}
	n := strconv.Itoa(page)
	err := run(ctx, out, "pdftoppm", "-f", n, "-l", n, "-cropbox", "-scale-to", strconv.Itoa(scanSide),
		"-gray", "-jpeg", "-jpegopt", "quality=80", path)
	switch {
	case out.cut:
		return picture{missing: TooLarge}
	case err != nil:
		return picture{missing: Failed}
	}
	p := picture{jpeg: out.buf.Bytes()}
	size, err := jpeg.DecodeConfig(bytes.NewReader(p.jpeg))
	// Of some square pages poppler rounds a side up, to one pixel more.
	if err != nil || max(size.Width, size.Height) > scanSide+1 {
		return picture{missing: Failed}
	}
	img, err := jpeg.Decode(bytes.NewReader(p.jpeg))
	if err != nil {
		return picture{missing: Failed}
	}
	// poppler writes even a gray picture with three channels.
	switch img := img.(type) {
	case *image.YCbCr:
		p.blank = isBlank(img.Y, img.YStride, img.Rect)
	case *image.Gray:
		p.blank = isBlank(img.Pix, img.Stride, img.Rect)
	}
	if !p.blank && min(size.Width, size.Height) < minSide {
		return picture{missing: Failed}
	}
	return p
}

// isBlank reports whether a page has the same shade all over, given the
// brightness of its pixels in rows of stride bytes. Yellow on white differs by
// some 30. In doubt it is not blank, and neither is the scan of an empty sheet
// with its noise: reading that costs little, and leaving out text is worse.
func isBlank(pix []uint8, stride int, b image.Rectangle) bool {
	var count [256]int
	for y := range b.Dy() {
		for _, v := range pix[y*stride:][:b.Dx()] {
			count[v]++
		}
	}
	total := b.Dx() * b.Dy()
	median := 0
	for seen := count[0]; seen*2 < total; seen += count[median] {
		median++
	}
	other := 0
	for v, n := range count {
		if v < median-8 || v > median+8 {
			other += n
		}
	}
	return other*200_000 < total
}
