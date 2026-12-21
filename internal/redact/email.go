package redact

import (
	"regexp"
	"strings"
)

var (
	// Accented, Cyrillic and Greek letters are allowed; Chinese is not, because
	// it is normally the sentence around the address ("我的邮箱a@b.com"). An
	// address whose own name is Chinese is therefore kept.
	email = regexp.MustCompile(`[\p{Latin}\p{Cyrillic}\p{Greek}\p{M}0-9._%+'-]+(?:@|%40)(?:[\p{Latin}\p{Cyrillic}\p{Greek}\p{M}0-9-]+\.)+[A-Za-z]{2,}`)
	// notMail is what has the shape of an address but is a file name
	// ("logo@2x.png") or a systemd unit ("getty@tty1.service"). None of these
	// endings is a top-level domain.
	notMail     = regexp.MustCompile(`(?i)\.(?:png|jpe?g|gif|svg|webp|js|service|socket|timer|target|mount)$`)
	escapedPath = regexp.MustCompile(`(?i)2F%40`)
	gitHost     = regexp.MustCompile(`(?i)^git@(?:[a-z0-9.-]*git[a-z0-9.-]*|bitbucket\.org)$`)
)

func findEmails(s string) []span {
	return scan(s, email, func(s string, m span) (span, bool) {
		text := s[m.start:m.end]
		if isAlnum(before(s, m.start)) || notMail.MatchString(text) {
			return m, false // the first is the tail of a candidate refused below
		}
		// "%2F%40name.x" is a path ("/@name.x") in an escaped link.
		if escapedPath.MatchString(text) {
			return m, false
		}
		text = strings.Replace(text, "%40", "@", 1)
		// git@host:owner/repo and git@github.com address a repository.
		if len(text) > 4 && strings.EqualFold(text[:4], "git@") {
			next := after(s, m.end)
			return m, next != ':' && next != '/' && !gitHost.MatchString(text)
		}
		return m, true
	})
}
