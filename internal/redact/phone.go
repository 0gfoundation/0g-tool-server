package redact

import (
	"regexp"
	"sort"
	"strings"
)

var (
	// The groupings in use: 3-4-4, 5-6, 4-4-3 and none.
	chinaMobile = regexp.MustCompile(`(?:(?:\+|00)?86[ -]?)?(?:1[3-9][0-9](?:[ .-]?[0-9]{4}){2}|1[3-9][0-9]{3}[ .-][0-9]{6}|` +
		`1[3-9][0-9]{2}(?: [0-9]{4} |-[0-9]{4}-|\.[0-9]{4}\.)[0-9]{3})`)
	// Numbers have 8 digits after a 3-digit area code, 7 or 8 after a 4-digit
	// one. "0755 2345 6789" with nothing but spaces is not accepted: "0388 2318
	// 1299" is a list of Hong Kong stock codes.
	chinaLandline = regexp.MustCompile(`\(?0(?:10|2[0-9])\)?[ -]{0,2}[2-8][0-9]{3}[ -]?[0-9]{4}|` +
		`(?:\(0[3-9][0-9]{2}\)[ -]{0,2}|0[3-9][0-9]{2}-)[2-8][0-9]{2,3}[ -]?[0-9]{4}|` +
		`0[3-9][0-9]{2} ?[2-8][0-9]{2,3}-?[0-9]{4}`)

	// usPhone is a US or Canadian number without "+1". Separators are required,
	// since ten digits in a row can be anything, and the second must not be a
	// space: "250 300 2024" and "200-300 2026" are lists.
	usPhone = regexp.MustCompile(`(?:1[ .-]{0,2})?(?:\([2-9][0-9]{2}\)[ .-]{0,2}[2-9][0-9]{2}[ .-]?|` +
		`[2-9][0-9]{2}[ ./-][2-9][0-9]{2}[.-])[0-9]{4}`)
	// extension goes with the number; extensionStart may touch it even if what
	// follows is not one ("415-555-0123ext").
	extension      = regexp.MustCompile(`^( ?(?i:x|ext\.?|extension):? ?[0-9]{1,5})(?:[^0-9A-Za-z]|$)`)
	extensionStart = regexp.MustCompile(`^(?i:x|ext)`)
	// 400 is no US area code but the prefix of Chinese service numbers
	// ("400-820-8820"), which are public.
	chinaService = regexp.MustCompile(`^(?:1[ .-]{0,2})?\(?400`)

	// intlPhone is "+" or "00", a country code, then digit groups.
	intlPhone = regexp.MustCompile(`(?:\+|00)(?:` + countryCodes + `)(?:[ .-]{0,2}\(?[0-9]+\)?)+`)

	// countryCodes is every assigned ITU E.164 code. "+8" and the
	// other time zones are not among them, except +7 and those starting with 1.
	countryCodes = `1|7|2[07]|3[0-469]|4[013-9]|5[1-8]|6[0-6]|8[1246]|9[0-58]|` +
		`2[1-69][0-9]|3[578][0-9]|42[0-9]|5[09][0-9]|6[789][0-9]|8[0578][0-9]|9[679][0-9]`

	dateStart = regexp.MustCompile(`^[ .-]*(?:19|20)[0-9]{2}[-./][0-9]{1,2}[-./][0-9]{1,2}`)
	label     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:tel|ph|phone|mobile|mob|cell|number|whatsapp|wechat|wx|vx|qq|call|ip|host|server)$`)
)

// phoneLabel reports whether s ends in a word that introduces a number, for
// numbers written right against it ("tel13800138000").
func phoneLabel(s string) bool { return label.MatchString(s) }

// listNumber is the "1." of a numbered list.
var listNumber = regexp.MustCompile(`(?:^|[^0-9A-Za-z.])[1-9][0-9]?\.$`)

// numberEdges reports whether m stands alone: not inside a longer number, a
// decimal, or a token such as a hash. "1.138…" is read as item 1 of a list,
// not as a decimal.
func numberEdges(s string, m span) bool {
	b := before(s, m.start)
	if !tokenStart(s, m.start) && !phoneLabel(s[:m.start]) {
		return false
	}
	if b == '.' && m.start > 1 && isDigit(s[m.start-2]) && !listNumber.MatchString(s[max(0, m.start-4):m.start]) {
		return false
	}
	a := after(s, m.end)
	return !isAlnum(a) && !(a == '.' && m.end+1 < len(s) && isDigit(s[m.end+1]))
}

func findPhones(s string, rd *reading) []span {
	landline := func(s string, m span) (span, bool) {
		return m, numberEdges(s, m) && !validBarcode(s[m.start:m.end])
	}
	// International first: "+49 151 2345 6789" ends in the shape of a mobile.
	mobile := func(s string, m span) (span, bool) {
		// Six zeros at the end make it an amount ("15000000000 won").
		return m, numberEdges(s, m) && !yearsOrRound(s[m.start:m.end]) && !strings.HasSuffix(s[m.start:m.end], "000000")
	}
	us := func(s string, m span) (span, bool) {
		// A hyphen and more digits on either side make it part of a longer
		// number, such as an ISBN ("978-988-8028-46-2").
		inside := m.start > 1 && s[m.start-1] == '-' && isDigit(s[m.start-2]) || after(s, m.end) == '-' && isDigit(after(s, m.end+1))
		alone := numberEdges(s, m) || extensionStart.MatchString(s[m.end:]) && numberEdges(s[:m.end], m)
		if !alone || inside || chinaService.MatchString(s[m.start:m.end]) {
			return m, false
		}
		if ext := extension.FindStringSubmatch(s[m.end:]); ext != nil {
			m.end += len(ext[1])
		}
		return m, true
	}
	patterns := []struct {
		re     *regexp.Regexp
		accept func(string, span) (span, bool)
	}{{intlPhone, acceptIntl}, {chinaMobile, mobile}, {chinaLandline, landline}, {usPhone, us}}

	// What each pattern finds on its own, and the private IPs. A number must not
	// begin inside one of these that started earlier: in "138 0013 8000
	// 10.0.0.5" the international pattern would read "0013 8000 10.0.0.5" and
	// leave "138" behind.
	// Computed only for a candidate, which few queries have.
	var earlier []span
	text := s
	startsLate := func(m span) bool {
		if earlier == nil {
			all := findPrivateIPs(text, &reading{avoid: true})
			for _, p := range patterns {
				all = append(all, scan(text, p.re, p.accept)...)
			}
			// One that starts inside another would itself be refused, so it
			// must not refuse a third ("138 0013 8000 13800 138000": not
			// "0013 8000 13800").
			sort.Slice(all, func(i, j int) bool { return all[i].start < all[j].start })
			earlier = []span{}
			for _, m := range all {
				if !startsInside(m, earlier) {
					earlier = append(earlier, m)
				}
			}
		}
		hit := startsInside(m, earlier)
		rd.avoided = rd.avoided || hit
		return hit
	}

	// Only with rd.avoid: the earlier one may be the false reading
	// ("10.0.0.5:138 0013 8000" reads as an address with port 138).
	// Two rounds: a number that touches one found later ("(021) 6234
	// 5678+44 7911 123456") is only found once that one is blanked. Leaving
	// it to the next pass is not enough, since a password rule may take its
	// start in this one.
	var out []span
	for round := 0; round < 2; round++ {
		for _, p := range patterns {
			accept := func(s string, m span) (span, bool) {
				got, ok := p.accept(s, m)
				return got, ok && !(rd.avoid && startsLate(got))
			}
			found := scan(s, p.re, accept)
			out = append(out, found...)
			s = blank(s, found)
		}
	}
	return out
}

// startsInside reports whether m begins inside one of others that starts
// before it and ends before it does.
func startsInside(m span, others []span) bool {
	for _, o := range others {
		if o.start < m.start && m.start < o.end && o.end < m.end {
			return true
		}
	}
	return false
}

var year = regexp.MustCompile(`^1[0-9]{3}$|^20[0-9]{2}$`)

var yearOrRound = regexp.MustCompile(`^(?:(?:19|20)[0-9]{2}|[0-9]{1,2}00|[0-9]+0000)$`)

// yearsOrRound reports whether a spaced number is really a list: every group
// after the first is a year or a round number ("F-150 2023 2024"), or the
// first two are years ("1990 2020 230 countries"). An unbroken number is not a
// list.
func yearsOrRound(number string) bool {
	groups := digits.FindAllString(number, -1)
	if len(groups) > 2 && year.MatchString(groups[0]) && year.MatchString(groups[1]) {
		return true
	}
	return len(groups) > 1 && allYearsOrRound(groups[1:])
}

func allYearsOrRound(groups []string) bool {
	for _, g := range groups {
		if !yearOrRound.MatchString(g) {
			return false
		}
	}
	return true
}

// validBarcode reports whether number is 12 or 13 unbroken digits with a
// correct UPC / EAN check digit.
func validBarcode(number string) bool {
	if len(number) != 12 && len(number) != 13 {
		return false
	}
	sum := 0
	for i := range len(number) {
		c := number[len(number)-1-i]
		if !isDigit(c) {
			return false
		}
		sum += int(c-'0') * (1 + i%2*2)
	}
	return sum%10 == 0
}

var countryCode = regexp.MustCompile(`^(?:` + countryCodes + `)`)

// maxIntlDigits is the longest number, country code included, in common
// countries where that is shorter than E.164's 15. It keeps a year after the
// number from being taken with it; elsewhere that can happen.
var maxIntlDigits = map[string]int{
	"1": 11, "7": 11, "31": 11, "33": 11, "34": 11, "44": 12, "49": 13, "55": 13, "60": 12, "61": 11, "63": 12,
	"65": 10, "66": 11, "81": 12, "82": 12, "84": 11, "86": 13, "91": 12, "852": 11, "853": 11, "886": 12, "971": 12,
}

// acceptIntl trims a candidate to the digit groups that make up one number: 11
// digits for +1 and +7, otherwise from 8 (10 after "00") to maxIntlDigits.
func acceptIntl(s string, m span) (span, bool) {
	plus := s[m.start] == '+'
	body := m.start + 1
	if !plus {
		body++
	}
	cc := countryCode.FindString(s[body:m.end])
	rest := body + len(cc)
	groups := digits.FindAllStringIndex(s[rest:m.end], -1)
	texts := digits.FindAllString(s[rest:m.end], -1)
	first := texts[0]

	// No number starts with 00 after its country code: that is a stock code
	// ("00700") or an amount ("+200000000").
	if strings.HasPrefix(first, "00") {
		return m, false
	}
	// Time zones and signed numbers: "GMT +1 2026-12-18 10:00", "UTC +10 2026",
	// "UTC +7 2024 2025 10", "S&P +500 2024 2026".
	if dateStart.MatchString(s[rest:]) || cc == "1" && first[0] < '2' || cc == "7" && first[0] < '3' || allYearsOrRound(texts) {
		return m, false
	}

	lo, hi := 8, 15
	if !plus {
		lo = 10
	}
	if n, ok := maxIntlDigits[cc]; ok {
		hi = n
	}
	if cc == "1" || cc == "7" {
		lo = 11
	}
	// "at+4915112345678": with an unbroken number, a letter may touch the plus.
	b := before(s, m.start)
	glued := plus && isAlnum(b) && !isDigit(b) && len(first) >= 8

	n, end := len(cc), 0
	if first[0] == '0' && cc != "39" {
		n-- // the domestic prefix in "+44 (0)20" and "+82 010"; Italy dials it
	}
	for _, loc := range groups {
		n += loc[1] - loc[0]
		if n > hi {
			break
		}
		// A group glued to letters ("4G") is not part of the number.
		at := span{m.start, rest + loc[1]}
		if n >= lo && (numberEdges(s, at) || glued && !isAlnum(after(s, at.end))) {
			end = at.end
		}
	}
	m.end = end
	return m, end > 0 && !validBarcode(s[m.start:end])
}
