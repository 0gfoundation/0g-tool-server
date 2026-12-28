// Package redact removes personal data and secrets from a search query before
// it leaves the TEE for a third-party search engine.
//
// The rules are the table in tee-server-tool-design.md §6.1. Matches are
// deleted, not replaced by a placeholder, so the rest of the query still
// searches well. Names, places and on-chain addresses are kept on purpose.
//
// Callers must bound the input first (the API allows 400 characters): running
// time grows with the square of the length.
//
// The package is pure: no I/O, no logging, no state. Callers must not log the
// input or Result.Query; Result.Redactions carries no content and may be logged.
package redact

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Type names one kind of removed content. The values are part of the API
// response (`redactions[].type`).
type Type string

const (
	Secret    Type = "secret"     // password, API key, JWT, bearer token, login, private key other than hex
	HexSecret Type = "hex_secret" // 64 or more hex digits
	Mnemonic  Type = "mnemonic"   // 12 or more consecutive English BIP-39 words
	Email     Type = "email"
	IDNumber  Type = "id_number" // mainland China resident ID
	BankCard  Type = "bank_card"
	Phone     Type = "phone"
	PrivateIP Type = "private_ip"
)

// Redaction is how many items of one type were removed.
type Redaction struct {
	Type  Type `json:"type"`
	Count int  `json:"count"`
}

// Result is the query to send and what was removed from it.
type Result struct {
	// Query is byte-identical to the input when nothing was removed, and ""
	// when a removal left no letters: stray digits and punctuation are not
	// worth a search.
	Query string
	// Redactions is in rule order and never nil, so it encodes as [].
	Redactions []Redaction
}

type rule struct {
	typ  Type
	find func(string, *reading) []span
}

// plain adapts a rule that has no choice to make.
func plain(find func(string) []span) func(string, *reading) []span {
	return func(s string, _ *reading) []span { return find(s) }
}

// rules run in this order; text taken by one rule is invisible to the later
// ones. An email's local part can be a phone number, and a card number can
// contain one, so the longer form goes first. Labelled passwords go last: the
// value has no shape of its own, so taking the first word of a spaced one
// ("password=4111 1111 1111 1111") would hide the rest from the other rules.
var rules = []rule{
	{Secret, plain(findSecrets)},
	{HexSecret, plain(findHexSecrets)},
	{Mnemonic, plain(findMnemonics)},
	{Email, plain(findEmails)},
	{IDNumber, findIDNumbers},
	{BankCard, findBankCards},
	{Phone, findPhones},
	{PrivateIP, findPrivateIPs},
	{Secret, plain(findPasswords)},
}

// Redact applies every rule to query until none matches: removing one item can
// bring the two halves of another together. Every pass that continues removed
// something, so the loop ends.
func Redact(query string) Result {
	counts := make(map[Type]int)
	out := query
	for {
		next, changed := pass(out, counts, true)
		if !changed {
			break
		}
		out = next
	}

	res := Result{Query: out, Redactions: []Redaction{}}
	for _, r := range rules {
		if n := counts[r.typ]; n > 0 {
			res.Redactions = append(res.Redactions, Redaction{r.typ, n})
			delete(counts, r.typ) // a type can have more than one rule
		}
	}
	if len(res.Redactions) > 0 && !strings.ContainsFunc(out, unicode.IsLetter) {
		res.Query = ""
	}
	return res
}

// span is a half-open byte range.
type span struct{ start, end int }

// match is a span found by rules[rule].
type match struct {
	span
	rule int
}

// numberRule reports whether the rule's matches depend on the reading.
func numberRule(t Type) bool {
	return t == IDNumber || t == BankCard || t == Phone || t == PrivateIP
}

// pass runs every rule once over s and removes what they found. With branch,
// a pass whose avoiding reading changed something also reads s the plain way
// and picks, per conflict, the reading that leaves less; see choose.
func pass(s string, counts map[Type]int, branch bool) (string, bool) {
	norm, offsets := normalize(s)
	matches, avoided := find(norm, true)
	if branch && avoided {
		plainMatches, _ := find(norm, false)
		matches = choose(s, norm, offsets, matches, plainMatches)
	}
	if len(matches) == 0 {
		return s, false
	}
	return apply(s, norm, offsets, matches, counts), true
}

// find runs every rule once over norm, each on what the earlier ones left.
func find(norm string, avoid bool) ([]match, bool) {
	rd := &reading{avoid: avoid}
	buf := []byte(norm)
	var out []match
	for i, r := range rules {
		for _, sp := range r.find(string(buf), rd) {
			for j := sp.start; j < sp.end; j++ {
				buf[j] = 0 // a boundary for all rules
			}
			out = append(out, match{sp, i})
		}
	}
	return out, rd.avoided
}

// apply removes matches, which are in rule order, from s and counts them.
func apply(s, norm string, offsets []int, matches []match, counts map[Type]int) string {
	out, _ := track(s, norm, offsets, removal(matches, len(norm), counts), nil)
	return out
}

// track removes the marked bytes of norm from s, each stretch becoming one
// space, and collapses spaces as strings.Fields does. With origin, which holds
// where each byte of s comes from, it returns the same for the result, -1 for
// the spaces it adds.
func track(s, norm string, offsets []int, removed []bool, origin []int) (string, []int) {
	var raw []byte
	var from []int
	for i := 0; i < len(norm); {
		if !removed[i] {
			for k := offsets[i]; k < offsets[i+1]; k++ {
				raw = append(raw, s[k])
				if origin != nil {
					from = append(from, origin[k])
				}
			}
			i++
			continue
		}
		for i < len(norm) && removed[i] {
			i++
		}
		raw = append(raw, ' ')
		if origin != nil {
			from = append(from, -1)
		}
	}
	var b strings.Builder
	var out []int
	space := false
	for k := 0; k < len(raw); {
		r, size := utf8.DecodeRune(raw[k:])
		if unicode.IsSpace(r) {
			space = true
			k += size
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
			if origin != nil {
				out = append(out, -1)
			}
		}
		space = false
		b.Write(raw[k : k+size])
		if origin != nil {
			out = append(out, from[k:k+size]...)
		}
		k += size
	}
	return b.String(), out
}

// removal marks the bytes that matches remove and counts the matches.
func removal(matches []match, n int, counts map[Type]int) []bool {
	removed := make([]bool, n)
	for _, m := range matches {
		counted := false // "password=13800138000": the phone rule took it
		for i := m.start; i < m.end; i++ {
			counted = counted || removed[i]
			removed[i] = true
		}
		if !counted && counts != nil {
			counts[rules[m.rule].typ]++
		}
	}
	return removed
}
