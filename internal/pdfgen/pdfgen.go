// Package pdfgen writes the PDF files that the tests parse. It is only for
// tests: no real document belongs in this repository.
package pdfgen

import (
	"bytes"
	"compress/zlib"
	"crypto/md5"
	"crypto/rc4"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"
)

// Doc describes a file.
type Doc struct {
	// Pages holds the text of each page, one line per "\n". An empty string is
	// a page without any content. Text that is not ASCII is written in a font
	// that is neither embedded nor mapped to Unicode, as some Chinese PDFs do:
	// reading it takes the CMaps of poppler-data.
	Pages []string
	// Drawing, if set, is the content of every page instead of Pages.
	Drawing []byte
	// Scanned are the pages, counted from 1, that also hold a picture. It is in
	// ten strips if Strips is set.
	Scanned []int
	Strips  bool
	// Broken are the pages that hold a large picture that cannot be decoded.
	Broken []int
	// Lost are the pages that hold one of 3 by 3 inches.
	Lost []int
	// White are the pages that hold a large picture that is all white.
	White []int
	// Many is how many more pictures, of no size to speak of, each page holds.
	Many int
	// Lined are the pages that also hold a thick line, which is no picture.
	Lined []int
	// MediaBox is the size of the pages; A4 if empty.
	MediaBox string
	// ToUnicode, if set, is what the letter B stands for, in UTF-16 as hex.
	ToUnicode string
	// Title goes into the document information, as given.
	Title string
	// Subtype, if set, goes there too, as the version of PDF/X.
	Subtype string
	// Encrypt encrypts the file. It cannot be opened without UserPassword,
	// unless that is empty.
	Encrypt      bool
	UserPassword string
	// Permissions is the /P entry of an encrypted file; -4 allows everything.
	Permissions int32
}

// Text is a file with one page for each string.
func Text(pages ...string) []byte { return Doc{Pages: pages}.Bytes() }

// Numbered is a file of n pages; page i, counted from 1, says "<word> i".
func Numbered(word string, n int) []byte {
	pages := make([]string, n)
	for i := range pages {
		pages[i] = fmt.Sprintf("%s %d", word, i+1)
	}
	return Text(pages...)
}

// Bomb is a small file whose pages hold 640,000 characters each.
func Bomb(pages int) []byte {
	line := "(" + strings.Repeat("A", 800) + ") Tj T*\n"
	return Doc{Pages: make([]string, pages), Drawing: []byte("BT /F1 1 Tf 1 TL 10 820 Td\n" + strings.Repeat(line, 800) + "ET")}.Bytes()
}

// Plan is a large sheet with 640,000 characters. poppler leaves out most of
// those that are less than 3 points wide, so it needs the room.
func Plan() []byte {
	line := "(" + strings.Repeat("A", 800) + ") Tj T*\n"
	return Doc{Pages: []string{""}, MediaBox: "0 0 2800 4200", Drawing: []byte("BT /F1 5 Tf 5 TL 10 4100 Td\n" + strings.Repeat(line, 800) + "ET")}.Bytes()
}

// Slow is a small file of one page that takes long to read: each million of
// lines, drawn on top of each other, costs seconds.
func Slow(lines int) []byte {
	line := "(" + strings.Repeat("A", 100) + ") Tj T*\n"
	return Doc{Pages: []string{""}, Drawing: []byte("BT /F1 1 Tf 0 TL 10 780 Td\n" + strings.Repeat(line, lines) + "ET")}.Bytes()
}

// Scan is a file whose only page is a picture.
func Scan() []byte {
	return Doc{Pages: []string{""}, Drawing: []byte(picture)}.Bytes()
}

// picture draws a checkerboard of four squares.
const picture = "q 500 0 0 500 50 50 cm\nBI /W 2 /H 2 /BPC 8 /CS /G ID \x00\xff\xff\x00 EI Q"

// Bytes returns the file.
func (d Doc) Bytes() []byte {
	// Objects: 1 catalog, 2 page tree, 3 and 4 fonts, 5 CID font, 6 its
	// descriptor, 7 information, then two per page.
	const first = 8
	w := &writer{}
	if d.Encrypt {
		w.setKey(d.UserPassword, d.Permissions)
	}
	w.buf.WriteString("%PDF-1.4\n")
	box := d.MediaBox
	if box == "" {
		box = "0 0 595 842"
	}
	w.object(1, "<< /Type /Catalog /Pages 2 0 R >>")
	var kids strings.Builder
	for i := range d.Pages {
		fmt.Fprintf(&kids, "%d 0 R ", first+2*i)
	}
	w.object(2, fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] >>", len(d.Pages), kids.String()))
	toUnicode, cmap := "", first+2*len(d.Pages)
	if d.ToUnicode != "" {
		toUnicode = fmt.Sprintf(" /ToUnicode %d 0 R", cmap)
	}
	w.object(3, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica"+toUnicode+" >>")
	w.object(4, "<< /Type /Font /Subtype /Type0 /BaseFont /STSong-Light /Encoding /UniGB-UCS2-H /DescendantFonts [5 0 R] >>")
	w.object(5, "<< /Type /Font /Subtype /CIDFontType0 /BaseFont /STSong-Light /CIDSystemInfo << /Registry "+
		w.str(5, "Adobe")+" /Ordering "+w.str(5, "GB1")+" /Supplement 2 >> /DW 1000 /FontDescriptor 6 0 R >>")
	w.object(6, "<< /Type /FontDescriptor /FontName /STSong-Light /Flags 6 /FontBBox [0 -200 1000 900] /ItalicAngle 0 /Ascent 800 /Descent -200 /CapHeight 800 /StemV 80 >>")
	info := "<< /Title " + w.str(7, d.Title)
	if d.Subtype != "" {
		info += " /GTS_PDFXVersion " + w.str(7, d.Subtype)
	}
	w.object(7, info+" >>")
	for i, text := range d.Pages {
		page, content := first+2*i, first+2*i+1
		w.object(page, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [%s] /Resources << /Font << /F1 3 0 R /F2 4 0 R >> >> /Contents %d 0 R >>", box, content))
		drawing := d.Drawing
		if drawing == nil {
			drawing = draw(text)
		}
		if slices.Contains(d.Scanned, i+1) {
			pic := picture
			if d.Strips {
				pic = strings.Repeat("1 0 0 1 0 50 cm\n"+strings.Replace(picture, "500 0 0 500 50 50", "500 0 0 50 50 50", 1)+"\n", 10)
			}
			drawing = append([]byte("q "+pic+" Q\n"), drawing...)
		}
		if slices.Contains(d.Broken, i+1) {
			drawing = append([]byte("q 500 0 0 500 50 50 cm\nBI /W 100 /H 100 /BPC 8 /CS /G /F /DCT ID junkjunkjunk EI Q\n"), drawing...)
		}
		if slices.Contains(d.Lost, i+1) {
			drawing = append([]byte("q 216 0 0 216 50 50 cm\nBI /W 100 /H 100 /BPC 8 /CS /G /F /DCT ID junkjunkjunk EI Q\n"), drawing...)
		}
		if slices.Contains(d.White, i+1) {
			drawing = append([]byte("q 500 0 0 500 50 50 cm\nBI /W 1 /H 1 /BPC 8 /CS /G ID \xff EI Q\n"), drawing...)
		}
		if d.Many > 0 {
			drawing = append([]byte(strings.Repeat("q 1 0 0 1 0 0 cm\nBI /W 1 /H 1 /BPC 8 /CS /G ID \x00 EI Q\n", d.Many)), drawing...)
		}
		if slices.Contains(d.Lined, i+1) {
			drawing = append([]byte("50 400 400 20 re f\n"), drawing...)
		}
		w.stream(content, drawing)
	}
	if d.ToUnicode != "" {
		w.stream(cmap, []byte("/CIDInit /ProcSet findresource begin 12 dict begin begincmap\n"+
			"1 begincodespacerange <00> <FF> endcodespacerange\n"+
			"1 beginbfchar <42> <"+d.ToUnicode+"> endbfchar\nendcmap end end"))
	}
	return w.finish()
}

func draw(text string) []byte {
	if text == "" {
		return nil
	}
	var b bytes.Buffer
	b.WriteString("BT 14 TL 50 800 Td\n")
	for _, line := range strings.Split(text, "\n") {
		font, hex := "/F1", fmt.Sprintf("%x", line)
		if strings.IndexFunc(line, func(r rune) bool { return r > 126 }) >= 0 {
			font, hex = "/F2", ""
			for _, u := range utf16.Encode([]rune(line)) {
				hex += fmt.Sprintf("%04x", u)
			}
		}
		fmt.Fprintf(&b, "%s 11 Tf <%s> Tj T*\n", font, hex)
	}
	b.WriteString("ET")
	return b.Bytes()
}

// writer lays out the objects of a file, encrypting them if key is set.
type writer struct {
	buf     bytes.Buffer
	offsets []int
	key     []byte // 40-bit RC4, the oldest of the standard methods
	encrypt string // the /Encrypt dictionary
}

var id = strings.Repeat("0123456789abcdef", 2)

func (w *writer) object(n int, body string) {
	for len(w.offsets) <= n {
		w.offsets = append(w.offsets, 0)
	}
	w.offsets[n] = w.buf.Len()
	fmt.Fprintf(&w.buf, "%d 0 obj\n%s\nendobj\n", n, body)
}

func (w *writer) stream(n int, content []byte) {
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	_, _ = zw.Write(content) // a bytes.Buffer never fails
	_ = zw.Close()
	data := w.crypt(n, z.Bytes())
	w.object(n, fmt.Sprintf("<< /Length %d /Filter /FlateDecode >>\nstream\n%s\nendstream", len(data), data))
}

func (w *writer) str(n int, s string) string { return fmt.Sprintf("<%x>", w.crypt(n, []byte(s))) }

func (w *writer) finish() []byte {
	start := w.buf.Len()
	fmt.Fprintf(&w.buf, "xref\n0 %d\n0000000000 65535 f \n", len(w.offsets))
	for _, off := range w.offsets[1:] {
		fmt.Fprintf(&w.buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&w.buf, "trailer\n<< /Size %d /Root 1 0 R /Info 7 0 R /ID [<%s> <%s>] %s >>\nstartxref\n%d\n%%%%EOF\n",
		len(w.offsets), id, id, w.encrypt, start)
	return w.buf.Bytes()
}

// setKey follows the standard security handler, revision 2 (PDF 32000-1,
// 7.6.3). The owner password is fixed.
func (w *writer) setKey(user string, permissions int32) {
	const padding = "\x28\xBF\x4E\x5E\x4E\x75\x8A\x41\x64\x00\x4E\x56\xFF\xFA\x01\x08\x2E\x2E\x00\xB6\xD0\x68\x3E\x80\x2F\x0C\xA9\xFE\x64\x53\x69\x7A"
	pad := func(s string) []byte { return []byte((s + padding)[:32]) }
	owner := md5.Sum(pad("owner password"))
	o := rc4Sum(owner[:5], pad(user))

	h := md5.New()
	h.Write(pad(user))
	h.Write(o)
	h.Write(binary.LittleEndian.AppendUint32(nil, uint32(permissions)))
	for i := 0; i < len(id); i += 2 {
		var b byte
		fmt.Sscanf(id[i:i+2], "%x", &b)
		h.Write([]byte{b})
	}
	w.key = h.Sum(nil)[:5]
	w.encrypt = fmt.Sprintf("/Encrypt << /Filter /Standard /V 1 /R 2 /O <%x> /U <%x> /P %d >>", o, rc4Sum(w.key, []byte(padding)), permissions)
}

func (w *writer) crypt(n int, data []byte) []byte {
	if w.key == nil {
		return data
	}
	k := md5.Sum(append(bytes.Clone(w.key), byte(n), byte(n>>8), byte(n>>16), 0, 0))
	return rc4Sum(k[:10], data)
}

func rc4Sum(key, data []byte) []byte {
	c, err := rc4.NewCipher(key)
	if err != nil {
		panic(err)
	}
	out := make([]byte, len(data))
	c.XORKeyStream(out, data)
	return out
}
