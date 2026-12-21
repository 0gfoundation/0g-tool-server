package redact

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// normalize returns the form the rules match on: full-width ASCII, Unicode
// spaces and dashes become plain ASCII, and invisible characters disappear, so
// none of them hides an item. offsets[i] is where byte i of the result comes
// from in s, with one extra entry for the end; invisible characters belong to
// the byte before them.
func normalize(s string) (string, []int) {
	var b strings.Builder
	offsets := make([]int, 0, len(s)+1)
	for i, r := range s {
		size := utf8.RuneLen(r)
		if r == utf8.RuneError {
			_, size = utf8.DecodeRuneInString(s[i:])
		}
		switch {
		case unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Variation_Selector, r):
			continue
		case r >= 0xFF01 && r <= 0xFF5E:
			r -= 0xFEE0
		case unicode.IsSpace(r) || unicode.IsControl(r):
			r = ' '
		case unicode.Is(unicode.Pd, r) || r == 0x2212:
			r = '-'
		}
		if r < utf8.RuneSelf {
			b.WriteByte(byte(r))
			offsets = append(offsets, i)
			continue
		}
		// Unchanged multi-byte rune: byte for byte.
		b.WriteString(s[i : i+size])
		for j := range size {
			offsets = append(offsets, i+j)
		}
	}
	return b.String(), append(offsets, len(s))
}
