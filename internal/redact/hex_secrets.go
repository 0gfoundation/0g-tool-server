package redact

import (
	"regexp"
	"strings"
)

var (
	hexRun = regexp.MustCompile(`(?:0[xX])?[0-9a-fA-F]{64,}`)
	// hexGroups is 64 digits in 2, 4 or 8 equal groups, as when a key is copied
	// over a line break.
	hexGroups = regexp.MustCompile(`(?:0[xX])?(?:` +
		`[0-9a-fA-F]{32}` + hexGap + `[0-9a-fA-F]{32}|` +
		`[0-9a-fA-F]{16}(?:` + hexGap + `[0-9a-fA-F]{16}){3}|` +
		`[0-9a-fA-F]{8}(?:` + hexGap + `[0-9a-fA-F]{8}){7})`)
	hexGroup = regexp.MustCompile(`[0-9a-fA-F]{8,}`)
	hexNext  = regexp.MustCompile(`^(?:[ ,;-]|\\n){1,4}([0-9a-fA-F]+)(?:[^0-9A-Za-z]|$)`)
	hexPrev  = regexp.MustCompile(`(?:^|[^0-9A-Za-z])([0-9a-fA-F]+)(?:[ ,;-]|\\n){1,4}$`)
)

// hexGap is between two groups, also when a line break is spelled out.
const hexGap = `(?: {1,4}|-| ?\\n? {0,4})`

// A private key and a transaction hash look the same; the key wins. A 40-digit
// address is too short to match. What touches the digits does not matter
// ("pk4c08…"): nothing else has that many in a row.
func findHexSecrets(s string) []span {
	out := scan(s, hexRun, func(s string, m span) (span, bool) {
		if isAlnum(after(s, m.end)) {
			// What follows may have begun with a hex digit ("api_key=").
			first := m.start + strings.IndexAny(s[m.start:m.end], "xX") + 1
			m.end = first + (m.end-first)/64*64
		}
		return m, true
	})
	return append(out, scan(blank(s, out), hexGroups, func(s string, m span) (span, bool) {
		if !tokenStart(s, m.start) || isAlnum(after(s, m.end)) {
			return m, false
		}
		// Only digits are something else, such as four card numbers.
		text := s[m.start:m.end]
		if !strings.ContainsAny(text, "abcdefABCDEF") {
			return m, false
		}
		// With more groups of that size it is a list, such as of MD5 sums.
		size := len(hexGroup.FindString(text))
		for _, near := range [][]string{hexNext.FindStringSubmatch(s[m.end:]), hexPrev.FindStringSubmatch(s[:m.start])} {
			if near != nil && len(near[1]) == size {
				return m, false
			}
		}
		return m, true
	})...)
}
