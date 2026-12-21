package redact

import (
	"regexp"
	"strings"
)

// digitGroups is digits split by spaces, hyphens or dots, the way people
// write long numbers.
var digitGroups = regexp.MustCompile(`[0-9]+(?:[ .-]{1,3}[0-9]+)*[Xx]?`)

var digits = regexp.MustCompile(`[0-9]+[Xx]?`)

// Lists of small numbers must not add up to a long one: every group has at
// least minGroup digits, except that the last may have minLastGroup.
const (
	minGroup     = 3
	minLastGroup = 2
)

// findNumbers returns the stretches of whole digit groups whose digits,
// joined, satisfy valid, preferring longer ones. Groups that all end in 0 are a
// list of model numbers ("RTX 4080 4090 5080 5090"). A stretch may not
// straddle a phone number; see straddles. An address that takes the start of
// a number as its port is the address rule's to read; see findPrivateIPs.
func findNumbers(s string, maxLen int, valid func(string) bool, rd *reading) []span {
	// Computed only for a candidate, which few queries have.
	var others []span
	straddlesOther := func(m span) bool {
		if !rd.avoid {
			return false
		}
		if others == nil {
			// Both readings of the phone numbers: a candidate either of them
			// would cut is worth a second reading.
			others = append([]span{}, findPhones(s, &reading{avoid: true})...) // not nil: found none
			others = append(others, findPhones(s, &reading{})...)
		}
		hit := straddles(m, others)
		rd.avoided = rd.avoided || hit
		return hit
	}
	var out []span
	for _, loc := range digitGroups.FindAllStringIndex(s, -1) {
		groups := digits.FindAllStringIndex(s[loc[0]:loc[1]], -1)
		for i := 0; i < len(groups); i++ {
			joined, best, round := "", -1, true
			for j := i; j < len(groups); j++ {
				g := s[loc[0]+groups[j][0] : loc[0]+groups[j][1]]
				if len(g) < minLastGroup || len(joined)+len(g) > maxLen {
					break
				}
				joined += g
				round = round && strings.HasSuffix(g, "0")
				if c := (span{loc[0] + groups[i][0], loc[0] + groups[j][1]}); valid(joined) && !(j > i && round) && checkedEdges(s, c) && !straddlesOther(c) {
					best = j
				}
				if len(g) < minGroup {
					break
				}
			}
			if best >= 0 {
				out = append(out, span{loc[0] + groups[i][0], loc[0] + groups[best][1]})
				i = best
			}
		}
	}
	return out
}

var (
	wordBefore = regexp.MustCompile(`(?:^|[^A-Za-z0-9])[A-Za-z]{2,}$`)
	wordAfter  = regexp.MustCompile(`^[A-Za-z]{2,}(?:[^A-Za-z0-9]|$)`)
)

// checkedEdges is numberEdges for numbers with a check digit. The digit is
// evidence enough to accept a whole word touching the number ("visa4111…",
// "4111…USD").
func checkedEdges(s string, m span) bool {
	if loc := wordBefore.FindStringIndex(s[:m.start]); loc != nil {
		return numberEdges(s[m.start:], span{0, m.end - m.start}) || wordAfter.MatchString(s[m.end:])
	}
	return numberEdges(s, m) || wordAfter.MatchString(s[m.end:]) && numberEdges(s[:m.end], m)
}

// straddles reports whether m takes part of one of others but not all of it.
// "(415) 555-2671 4111 1111 1111 1111" holds a valid card number from "2671"
// on; taking it would leave "(415) 555-" and "1111", which no rule matches.
// A number that contains a phone number entirely is still taken.
func straddles(m span, others []span) bool {
	for _, o := range others {
		if m.start < o.end && o.start < m.end && (o.start < m.start || o.end > m.end) {
			return true
		}
	}
	return false
}

func findIDNumbers(s string, rd *reading) []span { return twice(s, 18, validChinaID, rd) }
func findBankCards(s string, rd *reading) []span { return twice(s, 19, validCard, rd) }

// twice runs findNumbers again on what the first round left: a number that
// touches one found ("110105 19491231 002X.11010519491231002X") is only found
// once that one is blanked. Leaving it to the next pass is not enough, since a
// password rule may take its start in this one.
func twice(s string, maxLen int, valid func(string) bool, rd *reading) []span {
	found := findNumbers(s, maxLen, valid, rd)
	return append(found, findNumbers(blank(s, found), maxLen, valid, rd)...)
}

var chinaID = regexp.MustCompile(`^[1-9][0-9]{5}(?:19|20)[0-9]{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12][0-9]|3[01])[0-9]{3}[0-9Xx]$`)

// validChinaID checks the birth date and the GB 11643 check digit.
func validChinaID(n string) bool {
	if !chinaID.MatchString(n) {
		return false
	}
	weights := [17]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}
	sum := 0
	for i, w := range weights {
		sum += int(n[i]-'0') * w
	}
	return "10X98765432"[sum%11] == strings.ToUpper(n)[17]
}

// cardShape is the issuer prefixes and lengths in use. It leaves out what
// Luhn alone would let through one time in ten: millisecond timestamps (1…),
// ISBN-13 (97…) and most order numbers. Chinese debit cards starting with 9
// have 19 digits. 13-digit Visa numbers are no longer issued and look like
// German and Japanese barcodes.
var cardShape = regexp.MustCompile(`^(?:4[0-9]{15}(?:[0-9]{3})?|5[0-9]{15}|2[2-7][0-9]{14}|3[47][0-9]{13}|3[068][0-9]{12}|35[0-9]{14}|6[0-9]{15,18}|9[0-9]{18})$`)

func validCard(n string) bool {
	if !cardShape.MatchString(n) {
		return false
	}
	sum := 0
	for i := range len(n) {
		d := int(n[len(n)-1-i] - '0')
		if i%2 == 1 {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
	}
	return sum%10 == 0
}
