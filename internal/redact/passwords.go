package redact

import (
	"regexp"
	"strings"
)

// keyField is a field that holds a key ("api_key", "aws_secret_access_key").
const keyField = `(?i:(?:api|access|secret|private|account)[_-]?key|secret|token)`

var (
	passwordField = regexp.MustCompile(`^(?:(?i:(?:password|passwd|pwd)[0-9]?(?: +is)?|pass[0-9]?|pw(?: +is)?)|(?:密码|口令)[0-9]?[是为]?|` + keyField + `)`)
	// passwordLabel is the field and its separator. The field may end a longer
	// name ("DB_PASSWORD") and be quoted or indexed ("cfg['password'] = "). The
	// end covers code that joins strings ("password=" + "x").
	passwordLabel = regexp.MustCompile(`(?:(?i:(?:password|passwd|pwd)[0-9]?(?: +is)?|pass[0-9]?|pw(?: +is)?)|(?:密码|口令)[0-9]?[是为]?|` + keyField + `)(?:\\?["'` + "`" + `])?\]? *(?::?=+>?|:) *(?:["'] ?\+ ?)?`)

	shortField   = regexp.MustCompile(`^(?i:pw)(?: |$)`)
	onlyKeyField = regexp.MustCompile(`^` + keyField + `$`)
	// modelToken is the start of a model setting ("pad_token=[PAD]"), and
	// notKey a value that is a constant, a tag or a function call.
	modelToken = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:pad|eos|bos|unk|sep|cls|mask|max|image|stop|start|end|next)[_-]?$`)
	notKey     = regexp.MustCompile(`^(?:(?i:true|false|null|none|nil|undefined)(?:[^A-Za-z0-9]|$)|<[^>]*>|\[[A-Z]+\]|[A-Za-z_][A-Za-z0-9_.]*\()`)

	// passWord is the start of a word that ends in "pass".
	passWord = regexp.MustCompile(`(?i)(?:by|com|tres|sur|over|under|low|high|band)$`)

	quotedValue = regexp.MustCompile(`^(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|` + "`[^`]*`" + `|\\"[^"]*")`)
	// quotedMore is the rest of a value that goes on after its closing quote:
	// "ab"cd or "ab" + "cd".
	quotedMore = regexp.MustCompile(`^(?:(?:(?: *\+ *)?(?:"[^"]*"|'[^']*'))+|[A-Za-z0-9!@#$%^*~_-][^\s;&,` + cjk + `]*)`)
	// chineseQuoted is separate because these quotes are used in prose.
	chineseQuoted = regexp.MustCompile(`^(?:“[^”]*”|‘[^’]*’|「[^」]*」|『[^』]*』|【[^】]*】)`)
	// assignedValue ends at a space, or at Chinese text that is not followed
	// by more letters or digits: "密码=letmein登录失败" is a value and a
	// sentence, "password=abc中def" is one value. One that starts with Chinese
	// ends at a space only.
	assignedValue = regexp.MustCompile(`^(?:[^\s` + cjk + `]+(?:\p{Han}+[^\s,;` + cjk + `]*[A-Za-z0-9][^\s` + cjk + `]*)*|\S+)`)
	// proseValue is a word after a colon, up to a space or Chinese text.
	proseValue = regexp.MustCompile(`^[^\s` + cjk + `]+`)
	// userThenPassword is a user name before the password, and userLabel the
	// field for it when both share one label.
	userThenPassword = regexp.MustCompile(`^[^\s/` + cjk + `]+( ?/ ?| )([^\s/` + cjk + `][^\s` + cjk + `]*)`)
	userLabel        = regexp.MustCompile(`(?i)(?:账号|账户|帐号|用户名?|user(?:name)?|login|account|email)(?: ?[/&+,、和及与] ?| and | )?$`)
	// The next field of a URL query, connection string or object.
	nextAssign = regexp.MustCompile(`[&;,]["']?[A-Za-z_][A-Za-z0-9_.-]*["']?=`)
	nextColon  = regexp.MustCompile(`[&;,]["']?[A-Za-z_][A-Za-z0-9_.-]*["']?:`)
)

// findPasswords removes the separator and the value after a password field. The
// field name stays: it is worth searching for and, without a separator, is not
// matched again.
//
// "password=…" is an assignment, so its value goes whatever it looks like. An
// unquoted value ends at the first space; see assignedValue for where it ends
// in Chinese text. "password: …" is
// also how people write a title or a question ("password: how to choose a
// strong one"), so there the value must look like a password; see
// looksLikePassword. A password of plain words after a colon is therefore kept.
func findPasswords(s string) []span {
	return scan(s, passwordLabel, func(s string, m span) (span, bool) {
		field := passwordField.FindString(s[m.start:m.end])
		sep := s[m.start+len(field) : m.end]
		assign := strings.Contains(sep, "=")
		// "pass" is an ordinary word, so it counts only when assigned, and not
		// as the end of "bypass".
		if strings.EqualFold(strings.TrimRight(field, "0123456789"), "pass") &&
			(!assign || passWord.MatchString(s[:m.start])) {
			return m, false
		}
		// "pw" ends other words, "KPW" is a currency, and "pw=1000" is a setting:
		// the value has to look like a password. "淘口令" is a shopping link.
		if shortField.MatchString(field) {
			if isAlnum(before(s, m.start)) {
				return m, false
			}
			assign = false
		}
		if strings.HasPrefix(field, "口令") && strings.HasSuffix(s[:m.start], "淘") {
			return m, false
		}
		// Key fields are common words in code, so a comparison ("token == x")
		// and an arrow function ("token => …") do not count; "'token' => 'x'" does.
		if onlyKeyField.MatchString(field) {
			compare := strings.Contains(sep, "==") || strings.Contains(sep, "=>") && !strings.ContainsAny(sep, "\"'")
			setting := strings.EqualFold(field, "token") && modelToken.MatchString(s[:m.start])
			if !assign || compare || setting || notKey.MatchString(s[m.end:]) {
				return m, false
			}
		}
		cut := span{m.end - len(sep), m.end}

		if quoted := quotedValue.FindString(s[m.end:]); quoted != "" {
			cut.end += len(quoted)
			if assign {
				cut.end += len(beforePassword(quotedMore.FindString(s[cut.end:])))
			}
			// Quotes are how config files and JSON write a value. A quoted
			// phrase after a bare field may still be prose, such as an error
			// message.
			return cut, assign || strings.ContainsAny(sep, "\"'`") || !strings.Contains(quoted, " ") || looksLikePassword(quoted)
		}

		if quoted := chineseQuoted.FindString(s[m.end:]); quoted != "" {
			cut.end += len(quoted)
			return cut, assign || looksLikePassword(quoted)
		}

		valueRE, next := proseValue, nextColon
		if assign {
			valueRE, next = assignedValue, nextAssign
		} else if strings.Contains(sep, "=") { // "?pw=1000&ph=800"
			next = nextAssign
		}
		// Cut first: with many fields, looking to the end from each is slow.
		value := valueRE.FindString(beforePassword(s[m.end:]))
		if loc := next.FindStringIndex(value); loc != nil {
			value = value[:loc[0]]
		}
		if !assign {
			// "账号密码：admin hunter2", "密码：root / hunter2"
			if two := userThenPassword.FindStringSubmatch(s[m.end:]); two != nil && looksLikePassword(two[2]) &&
				(strings.Contains(two[1], "/") || userLabel.MatchString(s[:m.start])) {
				cut.end += len(two[0])
				return cut, true
			}
		}
		cut.end += len(value)
		return cut, value != "" && (assign || looksLikePassword(value) || leftover(value))
	})
}

// leftover reports whether another rule removed a part of value but not all of
// it, as the email rule does with "P@ssw0rd.com1".
func leftover(value string) bool {
	return strings.Contains(value, "\x00") && alnumRun.MatchString(value)
}

// passwordColon is a password field inside a value ("api_key=x,password: y").
// The short ones are more likely part of a password, unless something ends it.
var passwordColon = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])["']?(?i:password|passwd|pwd|密码)["']?[:=]|[,;& ]["']?(?i:pw|口令)["']?[:=]`)

// beforePassword cuts value where a password field starts, which must keep its
// name to be found.
func beforePassword(value string) string {
	if loc := passwordColon.FindStringIndex(value); loc != nil {
		return value[:loc[0]]
	}
	return value
}

const minPassword = 6

var (
	innerSymbol = regexp.MustCompile(`[A-Za-z0-9][!@#$%^*~]+[A-Za-z0-9]`)
	// joined is "admin_123".
	joined = regexp.MustCompile(`[A-Za-z]_[0-9]|[0-9]_[A-Za-z]`)
	// quantity is "128bit" or "30days", and also "1Password" and "2FA".
	quantity = regexp.MustCompile(`(?i)^[0-9]{1,4}(?:bits?|bytes?|chars?|characters?|digits?|letters?|words?|days?|hours?|hrs?|mins?|minutes?|` +
		`months?|years?|times?|steps?|way|factor|st|nd|rd|th|ms|[kmg]b?|[shdx]|fa)$|^1password$`)
	// techTerm is what is written like "hunter2" but is a usual subject of a
	// question about passwords.
	techTerm = regexp.MustCompile(`(?i)^(?:sha|aes|rsa|base|pbkdf|argon|oauth|ntlmv|wpa|windows|win|iphone|android|office|ubuntu|python|mysql|rfc|iso|nist|top)[0-9]+[a-z]{0,2}$|^(?:k8s|md5crypt|utf8mb4|ed25519|x86|log4j2?|0x[0-9a-f]+)$`)
)

// counting ends weak passwords such as "mysql123", but no version number.
var counting = regexp.MustCompile(`^(?:windows|win|iphone|android|office|ubuntu|python|mysql|top)123[0-9]*$`)

func isTechTerm(s string) bool {
	return techTerm.MatchString(s) && !counting.MatchString(strings.ToLower(s))
}

// looksLikePassword judges the text after "password:". It accepts
//   - 4 or more digits that are neither a year nor a round number ("000000" is
//     not a number at all);
//   - 6 or more characters with a symbol between letters or digits ("p@ssword");
//   - 6 or more characters where one part mixes letters and digits ("hunter2",
//     "admin_123"), except quantities and technical terms. "/", "," and the
//     like separate values ("admin/admin123").
//
// Anything else, links and code included, is taken for prose.
func looksLikePassword(v string) bool {
	if strings.Contains(v, "://") {
		return false
	}
	v = strings.Trim(v, "\"'`()[]{}<>.,;:!?“”‘’「」『』【】")
	if strings.Trim(v, "0123456789") == "" {
		return len(v) >= 4 && (v[0] == '0' || !yearOrRound.MatchString(v))
	}
	if len(v) < minPassword {
		return false
	}
	if innerSymbol.MatchString(v) {
		return true
	}
	for _, token := range strings.FieldsFunc(v, func(r rune) bool { return strings.ContainsRune(" /,;:|()", r) }) {
		if len(token) < minPassword {
			continue
		}
		if joined.MatchString(token) && !isTechTerm(strings.ReplaceAll(token, "_", "")) {
			return true
		}
		for _, part := range alnumRun.FindAllString(token, -1) {
			if strings.ContainsAny(part, "0123456789") && strings.Trim(part, "0123456789") != "" &&
				!quantity.MatchString(part) && !isTechTerm(part) {
				return true
			}
		}
	}
	return false
}
