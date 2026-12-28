package redact

import (
	"bytes"
	"encoding/base64"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	pemBlock = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`)
	// A block cut off before its END line, which is the usual case: an RSA key
	// is longer than a query may be. A body is required, so a question that only
	// quotes the BEGIN line is kept; header lines (Proc-Type, DEK-Info) may come
	// before it. A backslash is allowed because keys are often pasted from
	// JSON, with "\n" spelled out.
	pemCut = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----` +
		`(?:[ \\n]*[A-Za-z0-9+/=\\]{20,}|.{0,160}?[ \\n][A-Za-z0-9+/=\\]{40,})(?: *[A-Za-z0-9+/=\\]{20,})*`)
	pemTail = regexp.MustCompile(`^ +[A-Za-z0-9+/]{2,19}=*(?: |$)`)

	jwt = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}(?:\.[A-Za-z0-9_-]*)*`)

	// Keys with a vendor prefix.
	prefixedKey = regexp.MustCompile(strings.Join([]string{
		`(?:sk|pk|rk)_(?:live|test)_[A-Za-z0-9]{16,}`, // Stripe
		`whsec_[A-Za-z0-9+/=]{20,}`,                   // Stripe, Svix
		`gh[pousr]_[A-Za-z0-9]{30,}`,                  // GitHub
		`github_pat_[A-Za-z0-9_]{30,}`,                //
		`glpat-[A-Za-z0-9_-]{20,}`,                    // GitLab
		`(?:AKIA|ASIA)[A-Z0-9]{16}`,                   // AWS access key id
		`AIza[A-Za-z0-9_-]{35}`,                       // Google API key
		`ya29\.[A-Za-z0-9_-]{20,}`,                    // Google OAuth token
		`GOCSPX-[A-Za-z0-9_-]{20,}`,                   // Google OAuth client secret
		`xox[abeoprs]-[A-Za-z0-9-]{10,}`,              // Slack
		`xapp-[A-Za-z0-9-]{20,}`,                      //
		`hf_[A-Za-z0-9]{30,}`,                         // Hugging Face
		`gsk_[A-Za-z0-9]{30,}`,                        // Groq
		`xai-[A-Za-z0-9]{30,}`,                        // xAI
		`tvly-[A-Za-z0-9-]{20,}`,                      // Tavily
		`npm_[A-Za-z0-9]{30,}`,                        // npm
		`ntn_[A-Za-z0-9]{30,}`,                        // Notion
		`dop_v1_[a-f0-9]{40,}`,                        // DigitalOcean
		`SG\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}`,  // SendGrid
		`LTAI[A-Za-z0-9]{12,}`,                        // Alibaba Cloud
		`AKID[A-Za-z0-9]{28,}`,                        // Tencent Cloud
		`pplx-[A-Za-z0-9]{30,}`,                       // Perplexity
		`nvapi-[A-Za-z0-9_-]{30,}`,                    // NVIDIA
		`sk_[a-f0-9]{40,}`,                            // ElevenLabs
		`r8_[A-Za-z0-9]{30,}`,                         // Replicate
		`pypi-[A-Za-z0-9_-]{40,}`,                     // PyPI
		`dckr_pat_[A-Za-z0-9_-]{20,}`,                 // Docker Hub
		`lin_api_[A-Za-z0-9]{30,}`,                    // Linear
		`shp(?:at|ss|ca|pa)_[a-f0-9]{32}`,             // Shopify
		`ATATT3[A-Za-z0-9_=-]{30,}`,                   // Atlassian
		`dapi[a-f0-9]{32}`,                            // Databricks
		`figd_[A-Za-z0-9_-]{30,}`,                     // Figma
		`sbp_[a-f0-9]{40}`,                            // Supabase
		`PMAK-[a-f0-9]{24}-[a-f0-9]{34}`,              // Postman
		`glrt-[A-Za-z0-9_-]{20,}`,                     // GitLab runner
		`fw_[A-Za-z0-9]{20,}`,                         // Fireworks
		`AGE-SECRET-KEY-1[A-Z0-9]{50,}`,               // age
		`[0-9]{8,10}:AA[A-Za-z0-9_-]{33}`,             // Telegram bot
	}, "|"))

	// OpenAI-style keys, which 0G Router's own sk- / pk- / mk- keys follow.
	dashKey = regexp.MustCompile(`(?:sk|pk|mk)-[A-Za-z0-9_-]{16,}`)

	// Links that let whoever has them post, and the signature of an Azure one.
	webhook = regexp.MustCompile(`(?i:hooks\.slack\.com` + slash + `(?:services|workflows|triggers)|discord(?:app)?\.com` + slash + `api` + slash + `(?:v[0-9]+` + slash + `)?webhooks` + slash + `[0-9]+)` +
		`(?:` + slash + `[A-Za-z0-9_-]+)+`)
	signedLink = regexp.MustCompile(`(?:[?&;]|\\u0026|%26)sig=[A-Za-z0-9%+/_-]{30,}=*`)

	basicAuth = regexp.MustCompile(`(?i:basic)(?:%20|["'` + "`" + ` +]){1,6}([A-Za-z0-9+/]{4,}=*)`)

	bearer = regexp.MustCompile(`(?i:bearer(?: token)?)[ :="'<]+[A-Za-z0-9._~+/=-]{16,}`)
)

const slash = `(?:\\?/|%2[Ff])`

var slashes = regexp.MustCompile(slash)

// cjk is Chinese text and its punctuation.
const cjk = `\p{Han}\x{3000}-\x{303F}`

var (
	// credentialLink is a link with a ":" and later an "@", up to the host after
	// the last "@". It must not reach further: the text behind it can be the
	// first part of a spaced number.
	credentialLink = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s/?#:\[]*:[^\s]*@[A-Za-z0-9.:-]*`)
	webScheme      = regexp.MustCompile(`(?i)^(?:https?|wss?|docker|oci|(?:git\+)?ssh)://`)
	// webPort and anyPort are a port rather than the start of a password. For
	// web and registry links a path may follow ("http://web:3000/@alice"); for others
	// "root:1234/secret@db" is more likely a password. Chinese text after the
	// port is the sentence around the link in both. "#" starts a path only as
	// "#/", since "2024#Secret" is a likely password.
	webPort = regexp.MustCompile(`^(?:[0-9]{1,5}|\$[A-Z_]+|\$\{[A-Z_]+\})(?:[/?,|` + cjk + `]|#!?/)`)
	anyPort = regexp.MustCompile(`^[0-9]{1,5}[,|]?[` + cjk + `]`)
)

// credentials narrows a credentialLink to what must go: "user:password@", or
// all up to the last host when it is unclear where the password ends. That
// is so when it has an unescaped "/", "?" or "#". The user name goes too: it is
// half of the credential.
func credentials(s string, m span) (span, bool) {
	if b := before(s, m.start); isAlnum(b) && !isDigit(b) {
		return m, false // the tail of a candidate refused below ("ttp://")
	}
	link := s[m.start:m.end]
	m.start += strings.Index(link, "://") + len("://")
	rest := s[m.start:m.end]
	password := rest[strings.Index(rest, ":")+1:]
	if anyPort.MatchString(password) || webScheme.MatchString(link) && webPort.MatchString(password) {
		return m, false
	}

	authority := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority = rest[:i]
	}
	at := strings.LastIndex(authority, "@")
	host := authority[at+1:]
	// A later "@" can belong to the path ("u:p@example.com/@alice") or show
	// that the password goes on ("u:p@ss/word@db"); the host decides.
	isHost := strings.ContainsAny(host, ".:") || host == "localhost"
	if at > strings.Index(rest, ":") && (isHost || !strings.Contains(rest[len(authority):], "@")) {
		m.end = m.start + at + 1
	}
	return m, true
}

// secretPattern is a pattern for the candidate and the check on it, as in scan.
type secretPattern struct {
	re     *regexp.Regexp
	accept func(string, span) (span, bool)
}

// keyPatterns find the secrets that show by themselves what they are.
var keyPatterns = append([]secretPattern{{jwt, token}, {prefixedKey, token}, {dashKey, dashed}, {webhook, webhookKey}, {signedLink, whole}}, walletPatterns...)

// webhookKey tells a real link from one in the documentation, which ends in
// words or in "XXXX". A key is a long part of the path in mixed case, with a
// digit or without the hyphens of a title.
func webhookKey(s string, m span) (span, bool) {
	for _, part := range slashes.Split(s[m.start:m.end], -1) {
		if len(part) >= 20 && strings.ToLower(part) != part && strings.ToUpper(part) != part &&
			(strings.ContainsAny(part, "0123456789") || !strings.ContainsAny(part, "-_")) {
			return m, true
		}
	}
	return m, false
}

func whole(_ string, m span) (span, bool) { return m, true }

// token and dashed accept a key. Its prefix can also start an ordinary
// hyphenated name, so the match must look random as well.
func token(s string, m span) (span, bool) {
	return m, tokenStart(s, m.start) && (looksRandom(s[m.start:m.end]) || mixedCase(s[m.start+4:m.end]))
}

func dashed(s string, m span) (span, bool) {
	return m, tokenStart(s, m.start) && (looksRandom(s[m.start+3:m.end]) || mixedCase(s[m.start+3:m.end]) && strings.ContainsAny(s[m.start+3:m.end], "0123456789"))
}

// telegramPath is a Telegram bot token as it stands in a link. token refuses it
// because of the letter before it.
var telegramPath = regexp.MustCompile(`/bot[0-9]{8,10}:AA[A-Za-z0-9_-]{33}`)

// HasKey reports whether s contains a key with a known prefix, a JWT, the private
// key of a wallet, or a link that is a secret. It is
// for text that is too long for Redact, such as a link, and must be refused
// rather than changed.
func HasKey(s string) bool {
	norm, _ := normalize(s)
	if telegramPath.MatchString(norm) {
		return true
	}
	for _, p := range keyPatterns {
		if len(scan(norm, p.re, p.accept)) > 0 {
			return true
		}
	}
	return len(findByteLists(norm)) > 0
}

func findSecrets(s string) []span {
	bearerToken := func(s string, m span) (span, bool) {
		return m, !isAlnum(before(s, m.start)) && looksRandom(s[m.start+len("bearer"):m.end])
	}
	// The base64 of "user:password". Ordinary words after "basic" can be base64
	// as well, but do not decode to text with a ":".
	basicLogin := func(s string, m span) (span, bool) {
		value := strings.TrimRight(basicAuth.FindStringSubmatch(s[m.start:m.end])[1], "=")
		login, err := base64.RawStdEncoding.DecodeString(value)
		return m, err == nil && !isAlnum(before(s, m.start)) && bytes.Contains(login, []byte(":")) &&
			utf8.Valid(login) && !bytes.ContainsFunc(login, unicode.IsControl)
	}
	cutBlock := func(s string, m span) (span, bool) {
		// The last, short line of the body, unless it reads as a word.
		if tail := pemTail.FindString(s[m.end:]); strings.ContainsAny(tail, "0123456789+/=") {
			m.end += len(strings.TrimRight(tail, " "))
		}
		return m, true
	}

	var out []span
	for _, p := range append([]secretPattern{
		{pemBlock, whole}, {pemCut, cutBlock}, {bearer, bearerToken}, {basicAuth, basicLogin}, {credentialLink, credentials},
	}, keyPatterns...) {
		found := scan(s, p.re, p.accept)
		out = append(out, found...)
		s = blank(s, found)
	}
	return append(out, findByteLists(s)...)
}

// escaped is a URL escape ("%3D") or a spelled-out control character ("\n"),
// whose last character is not part of what follows.
var escaped = regexp.MustCompile(`(?:%[0-9A-Fa-f]{2}|\\[nrt])$`)

func tokenStart(s string, i int) bool {
	return !isAlnum(before(s, i)) || escaped.MatchString(s[max(0, i-3):i])
}

var alnumRun = regexp.MustCompile(`[A-Za-z0-9]+`)

// looksRandom tells a key from a hyphenated name ("sk-hynix-hbm4-2026"): some
// unbroken part is 12 or more characters mixing letters and digits, or 20 or
// more of anything.
func looksRandom(s string) bool {
	for _, part := range alnumRun.FindAllString(s, -1) {
		if len(part) >= 20 || len(part) >= 12 && strings.ContainsAny(part, "0123456789") && strings.Trim(part, "0123456789") != "" {
			return true
		}
	}
	return false
}

var caseChange = regexp.MustCompile(`[a-z][A-Z]|[0-9][a-z]`)

// mixedCase catches a key whose "-" and "_" leave no part long enough for
// looksRandom. Names change case only between words ("sk-SK-Chirp3-HD").
func mixedCase(s string) bool {
	return strings.ToLower(s) != s && strings.ToUpper(s) != s && caseChange.MatchString(s)
}
