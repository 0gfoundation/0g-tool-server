package redact

import (
	"regexp"
)

var hexRun = regexp.MustCompile(`(?:0[xX])?[0-9a-fA-F]{64,}`)

// A private key and a transaction hash look the same; the key wins. A 40-digit
// address is too short to match.
func findHexSecrets(s string) []span {
	return scan(s, hexRun, func(s string, m span) (span, bool) {
		return m, tokenStart(s, m.start) && !isAlnum(after(s, m.end))
	})
}
