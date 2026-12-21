package redact

import (
	"regexp"
)

// Go's regexp has no lookaround, so a rule is a pattern for the candidate plus
// code for what may stand next to it.

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isAlnum(c byte) bool {
	return isDigit(c) || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// before and after return the neighbouring byte, or 0 at the ends.
func before(s string, i int) byte {
	if i == 0 {
		return 0
	}
	return s[i-1]
}

func after(s string, i int) byte {
	if i >= len(s) {
		return 0
	}
	return s[i]
}

// scan returns the non-overlapping matches of re that accept approves. accept
// may shorten the match. After a refusal the search resumes one byte later, so
// a refused candidate cannot hide a good one that overlaps it.
func scan(s string, re *regexp.Regexp, accept func(s string, m span) (span, bool)) []span {
	var out []span
	for pos := 0; pos < len(s); {
		loc := re.FindStringIndex(s[pos:])
		if loc == nil {
			break
		}
		m := span{pos + loc[0], pos + loc[1]}
		if got, ok := accept(s, m); ok {
			out = append(out, got)
			pos = got.end
		} else {
			pos = m.start + 1
		}
	}
	return out
}

// blank overwrites spans so the next pattern of the same rule skips them.
func blank(s string, spans []span) string {
	if len(spans) == 0 {
		return s
	}
	b := []byte(s)
	for _, sp := range spans {
		for i := sp.start; i < sp.end; i++ {
			b[i] = 0
		}
	}
	return string(b)
}
