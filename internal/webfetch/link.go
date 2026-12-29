package webfetch

import (
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/0gfoundation/0g-tool-server/internal/redact"
)

const (
	maxLinkChars = 2048
	// maxEscapes is how many times over a link may be escaped. A link inside a
	// link inside a link needs 3.
	maxEscapes = 5
)

// allowed reports whether link may be sent to Exa: a public web page, and
// nothing in the link that looks like a credential. A link is refused, never
// changed: without its credential it would normally not work.
func allowed(link string) bool {
	if utf8.RuneCountInString(link) > maxLinkChars {
		return false
	}
	// Browsers drop some of these, so the link could be another one than
	// url.Parse sees. RuneError is what the JSON decoder made of broken text.
	if strings.ContainsFunc(link, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == utf8.RuneError }) {
		return false
	}
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.User != nil {
		return false
	}
	return publicHost(u.Hostname()) && !hasCredential(link)
}

// publicHost reports whether host can be on the internet, by its name alone: a
// public name for a private address is not noticed.
func publicHost(host string) bool {
	if strings.ContainsFunc(host, lookalike) {
		return false
	}
	host = strings.TrimSuffix(asciiForms(host), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		return publicIP(ip)
	}
	labels := strings.Split(host, ".")
	last := labels[len(labels)-1]
	if len(labels) < 2 || last == "" {
		return false // "localhost", "router", or "2130706433", which is 127.0.0.1
	}
	if numeric.MatchString(last) {
		return false // another spelling of an IPv4 address: "127.1", "0x7f.0.0.1"
	}
	switch last {
	case "localhost", "localdomain", "local", "internal", "intranet", "lan", "home", "corp", "private":
		return false
	}
	return !strings.HasSuffix(host, ".home.arpa")
}

var numeric = regexp.MustCompile(`^(?:[0-9]+|0x[0-9a-f]*)$`)

// asciiForms returns host in lower case, with full-width characters and dots
// replaced and invisible ones dropped, much as a browser does before it looks
// a name up. For what it leaves out, see lookalike.
func asciiForms(host string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			r -= 0xFEE0
		case r == '。' || r == '｡':
			r = '.'
		case unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Variation_Selector, r):
			return -1
		}
		return unicode.ToLower(r)
	}, host)
}

// lookalike reports characters that a browser may turn into ASCII ("⑤", "ⓛ",
// "𝐥", "ˡ") or drop. The list covers the usual ones, not all of Unicode.
func lookalike(r rune) bool {
	if r == '〇' {
		return false // a number to Unicode, but an ordinary Chinese character
	}
	if unicode.In(r, unicode.No, unicode.Nl, unicode.Other_Default_Ignorable_Code_Point) {
		return true
	}
	for _, block := range [][2]rune{
		{0x017F, 0x017F},   // long s
		{0x02B0, 0x02FF},   // raised letters, as the next two
		{0x1D2C, 0x1DBF},   //
		{0x2070, 0x209F},   //
		{0x2100, 0x214F},   // letterlike symbols
		{0x24B6, 0x24E9},   // letters in circles
		{0x3300, 0x33FF},   // units in one square
		{0xFB00, 0xFB06},   // ligatures
		{0x1D400, 0x1D7FF}, // mathematical letters
		{0x1F100, 0x1F1E5}, // letters in squares; the flags follow
		{0x1FBF0, 0x1FBF9}, // segmented digits
	} {
		if r >= block[0] && r <= block[1] {
			return true
		}
	}
	return false
}

var (
	nonPublicV4 = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"), // carrier NAT, also used inside clouds
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"), // documentation, as the next two
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"), // benchmarks
		netip.MustParsePrefix("240.0.0.0/4"),
	}
	publicV6 = netip.MustParsePrefix("2000::/3")
	// nonPublicV6 are the exceptions inside publicV6.
	nonPublicV6 = []netip.Prefix{
		netip.MustParsePrefix("2001::/23"), // special uses, such as Teredo tunnels
		netip.MustParsePrefix("2002::/16"), // 6to4 tunnels, which hold an IPv4 address
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("3fff::/20"),
	}
)

func publicIP(ip netip.Addr) bool {
	not := nonPublicV6
	if ip.Is4() {
		if !ip.IsGlobalUnicast() || ip.IsPrivate() {
			return false
		}
		not = nonPublicV4
	} else if !publicV6.Contains(ip) {
		return false // also an IPv4 address in IPv6 form, or one with a zone
	}
	for _, p := range not {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// innerUser is "user@" or "user:password@" in a link, possibly one inside the
// link. Browsers read "\" as "/". A "&" can be part of a password, but without
// a ":" it more likely starts the next parameter, which may be an address.
var innerUser = regexp.MustCompile(`:[/\\]{2,}(?:[^/\\?#\s@]*:[^/\\?#\s@]*|[^/\\?#&\s@]*)@`)

// hasCredential looks at the link as it is and with its escapes undone, once
// for each time that they can be: a parameter can hold a whole link. The search
// for keys is slow, and undoing an escape does not break a key up, so that one
// only looks at the first and the last form.
func hasCredential(link string) bool {
	if redact.HasKey(link) {
		return true
	}
	for i := range maxEscapes + 1 {
		if innerUser.MatchString(link) || hasSecretParam(link) {
			return true
		}
		next := unescape(link)
		if next == link {
			return i > 0 && redact.HasKey(link)
		}
		link = next
	}
	return true // no ordinary link goes this deep
}

var escape = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)

// unescape undoes every valid escape once. url.PathUnescape would refuse the
// whole link for one invalid escape.
func unescape(s string) string {
	return escape.ReplaceAllStringFunc(s, func(e string) string {
		out, _ := url.PathUnescape(e)
		return out
	})
}

// hasSecretParam reports whether a parameter of link has the name of a secret.
// The fragment counts: sign-in pages pass tokens there. Without a "=" it is a
// heading ("#api-key"), not a parameter.
func hasSecretParam(link string) bool {
	parts := strings.FieldsFunc(link, func(r rune) bool { return strings.ContainsRune("?&;#", r) })
	for _, part := range parts[min(1, len(parts)):] { // the first is not a parameter
		name, value, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		name = plainName(name)
		if secretName(name) || maybeSecretName(name) && !ordinaryValue(value, name == "key") {
			return true
		}
	}
	return false
}

// secretNames are whole parameter names, secretEnds also the end of longer
// ones ("X-Amz-Signature"), with or without a number behind. Case and
// punctuation do not matter. "token" and "key" are not among the ends because of "page_token",
// "inputToken" of a token exchange, and "sort_key".
var (
	secretNames = map[string]bool{
		"token": true, "sig": true, "sign": true, "auth": true, "authorization": true,
		"pass": true, "pwd": true, "jwt": true, "bearer": true, "appkey": true,
		"idtoken": true, "usertoken": true, "logintoken": true, "resettoken": true, "otptoken": true,
	}
	secretEnds = []string{
		"accesstoken", "authtoken", "refreshtoken", "sessiontoken", "securitytoken", "bearertoken",
		"privatetoken", "secrettoken", "csrftoken", "xsrftoken", "verificationtoken", "confirmationtoken", "invitetoken", "bottoken", "apitoken", "githubtoken",
		"apikey", "apikeyid", "authkey", "accesskey", "accesskeyid", "secretkey", "privatekey", "subscriptionkey",
		"signature", "secret", "secrets", "password", "passcode", "passwd", "passphrase", "credential", "credentials",
		"accesscode", "authcode", "authorizationcode", "verificationcode", "otpcode", "codeverifier", "oauthverifier", "otp",
	}
	// maybeSecretNames and maybeSecretEnds are as common for something else:
	// "?code=600519" is a share, "?key=c-major" a scale. Their value decides.
	maybeSecretNames = map[string]bool{"key": true, "sid": true, "connectsid": true, "sess": true}
	maybeSecretEnds  = []string{"code", "ticket", "session", "sessionid", "sessionkey", "sessid"}
	// notCodes end in "code" and hold no secret: a place, a character.
	notCodes = map[string]bool{"geocode": true, "unicode": true}
)

// plainName is name in lower case, without its punctuation.
func plainName(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return -1
	}, name)
}

func secretName(name string) bool {
	if secretNames[name] {
		return true
	}
	// Not for the names above: "token0" and "token1" are a trading pair.
	name = strings.TrimRight(name, "0123456789")
	for _, end := range secretEnds {
		if strings.HasSuffix(name, end) {
			return true
		}
	}
	return false
}

func maybeSecretName(name string) bool {
	name = strings.TrimRight(name, "0123456789")
	if maybeSecretNames[name] {
		return true
	}
	if notCodes[name] {
		return false
	}
	for _, end := range maybeSecretEnds {
		if strings.HasSuffix(name, end) {
			return true
		}
	}
	return false
}

const (
	maxShortValue = 10
	maxPlainWord  = 24
)

// camelCase is words of 3 letters or more written as one ("AccessDenied").
var camelCase = regexp.MustCompile(`^[A-Za-z][a-z]{2,}(?:[A-Z][a-z]{2,})*$`)

// ordinaryValue reports whether the value of a parameter that maybeSecretName
// is for is too plain for a credential. Its words must each be letters or a
// number ("INFRA-12345", "手机") and not too long, unless all of it is short
// ("B08N5WRWNW"). With wordsOnly, short values get no exception, numbers and
// camel case are out, and the limit is for the whole value ("c-major").
//
// Not told apart from these: a short code sent to a person ("code=123456"), a
// password made of words, and random letters all in one case.
func ordinaryValue(value string, wordsOnly bool) bool {
	for range maxEscapes {
		value = unescape(value)
	}
	n := utf8.RuneCountInString(value)
	if wordsOnly && n > maxPlainWord {
		return false
	}
	short := n <= maxShortValue && !wordsOnly
	for _, word := range strings.FieldsFunc(value, func(r rune) bool { return strings.ContainsRune(" +-_.,:/'#♯♭", r) }) {
		if utf8.RuneCountInString(word) > maxPlainWord {
			return false
		}
		letters, digits, inner := false, false, false
		for i, r := range word {
			switch {
			case r >= '0' && r <= '9':
				digits = true
			case unicode.IsLetter(r) || unicode.IsMark(r):
				letters = true
				inner = inner || i > 0 && unicode.IsUpper(r)
			default:
				return false
			}
		}
		switch {
		case digits && wordsOnly:
			return false
		case short:
		case letters && digits:
			return false
		case inner && word != strings.ToUpper(word) && (wordsOnly || !camelCase.MatchString(word)):
			return false
		}
	}
	return true
}
