package redact

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// asciiDigit returns the plain form of a decimal digit of another script, such
// as Arabic. Unicode has them in runs of ten, from 0 to 9.
func asciiDigit(r rune) rune {
	for _, t := range unicode.Nd.R16 {
		if rune(t.Lo) <= r && r <= rune(t.Hi) {
			return '0' + (r-rune(t.Lo))%10
		}
	}
	for _, t := range unicode.Nd.R32 {
		if rune(t.Lo) <= r && r <= rune(t.Hi) {
			return '0' + (r-rune(t.Lo))%10
		}
	}
	return r
}

// otherDigit reports a digit that is neither ASCII nor its full-width form.
func otherDigit(r rune) bool {
	return r > unicode.MaxASCII && (r < 0xFF10 || r > 0xFF19) && unicode.IsDigit(r)
}

// startsAlnum reports whether s starts with a letter or digit, full-width or
// not, once the characters that normalize drops are gone.
func startsAlnum(s string) bool {
	r, _ := utf8.DecodeRuneInString(strings.TrimLeftFunc(s, invisible))
	if r >= 0xFF01 && r <= 0xFF5E {
		r -= 0xFEE0
	}
	return r < utf8.RuneSelf && isAlnum(byte(r))
}

func invisible(r rune) bool {
	return unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Variation_Selector, r)
}

// normalize returns the form the rules match on: full-width ASCII, digits of
// other scripts, Unicode spaces and dashes become plain ASCII, and invisible
// characters disappear, so none of them hides an item. offsets[i] is where byte
// i of the result comes from in s, with one extra entry for the end; invisible
// characters belong to the byte before them. Digits of other scripts that touch
// ASCII letters or digits stay as they are: they are the end of that item.
func normalize(s string) (string, []int) {
	var b strings.Builder
	offsets := make([]int, 0, len(s)+1)
	digitsEnd, convert := 0, false // of the digits of another script at hand
	for i, r := range s {
		size := utf8.RuneLen(r)
		if r == utf8.RuneError {
			_, size = utf8.DecodeRuneInString(s[i:])
		}
		if otherDigit(r) {
			if i >= digitsEnd {
				rest := strings.TrimLeftFunc(s[i:], otherDigit)
				digitsEnd = len(s) - len(rest)
				convert = (b.Len() == 0 || !isAlnum(b.String()[b.Len()-1])) && !startsAlnum(rest)
			}
			if convert {
				r = asciiDigit(r)
			}
		}
		switch {
		case invisible(r):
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
