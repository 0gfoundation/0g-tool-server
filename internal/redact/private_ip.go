package redact

import (
	"net/netip"
	"regexp"
	"strings"
)

var (
	ipv4 = regexp.MustCompile(`[0-9]{1,3}(?:\.[0-9]{1,3}){3}`)
	ipv6 = regexp.MustCompile(`[0-9A-Fa-f]{1,4}:[0-9A-Fa-f:]+`)
	// ipSuffix is a port or prefix length, meaningless once the address is gone.
	ipSuffix = regexp.MustCompile(`^(?::[0-9]{1,5}|/[0-9]{1,3})`)
	// suffixThenNumber is what may follow a suffix that is really the start of
	// the next item ("10.0.0.5:192.168.1.5", "10.0.0.5:415-555-2671"). Only
	// the avoiding reading leaves such a suffix.
	suffixThenNumber = regexp.MustCompile(`^[. -][0-9]`)
	scheme           = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.]*://$`)
	hexColon         = regexp.MustCompile(`[0-9A-Fa-f:]:$`)

	cgnat = netip.MustParsePrefix("100.64.0.0/10")
)

// ipSuffixLen returns the length of the port or prefix length at the end of a
// private IP match, or 0 when the match ends with the address
// ("fd00::1:415" is one).
func ipSuffixLen(match string) int {
	if _, err := netip.ParseAddr(match[len(scheme.FindString(match)):]); err == nil {
		return 0
	}
	return len(match) - strings.LastIndexAny(match, ":/")
}

// Loopback and link-local addresses are kept: they are the same on every
// machine, and error messages containing them are common searches.
func findPrivateIPs(s string, rd *reading) []span {
	accept := func(s string, m span) (span, bool) {
		// "1.10.0.0.1" is a version, not an item of a list.
		if !numberEdges(s, m) || before(s, m.start) == '.' {
			return m, false
		}
		// The colon after "…::1: no route" ends the address.
		if text := s[m.start:m.end]; strings.HasSuffix(text, ":") && !strings.HasSuffix(text, "::") {
			m.end--
		}
		text := s[m.start:m.end]
		if strings.Contains(text, ":") && hexColon.MatchString(s[:m.start]) {
			return m, false // the middle of a longer address or a MAC
		}
		ip, err := netip.ParseAddr(text)
		if err != nil || !(ip.IsPrivate() || cgnat.Contains(ip)) {
			return m, false
		}
		if suffix := ipSuffix.FindString(s[m.end:]); suffix != "" && !isDigit(after(s, m.end+len(suffix))) {
			if rd.avoid && suffixThenNumber.MatchString(s[m.end+len(suffix):]) {
				rd.avoided = true
			} else {
				m.end += len(suffix)
			}
		}
		m.start -= len(scheme.FindString(s[:m.start]))
		return m, true
	}
	return append(scan(s, ipv4, accept), scan(s, ipv6, accept)...)
}
