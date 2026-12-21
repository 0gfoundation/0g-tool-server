package redact

import (
	"regexp"
	"strings"
	"testing"
)

// numberItems are numbers written the way people write them. Each must be
// removed whatever stands next to it.
var numberItems = []string{
	"(415) 555-2671", "415-555-2671", "415.555.2671", "415 555-2671", "1-415-555-2671",
	"+1 415 555 2671", "+44 20 7946 0958", "+86 138 0013 8000",
	"13800138000", "138 0013 8000", "138-0013-8000", "010-62345678", "0571 87654321",
	"4111 1111 1111 1111", "4111-1111-1111-1111", "4111111111111111", "5555 5555 5555 4444",
	"3782 822463 10005", "6222 0212 3456 7890 128",
	chinaIDExample, "110105 19491231 002X",
	"192.168.77.13", "10.0.0.5:8080",
}

var numberSeparators = []string{" ", "  ", ", ", "，", "; ", " - ", "/", " | ", "\n", ":", "：", ": "}

// numberPrefixes are short numbers that do not look like a phone number.
var numberPrefixes = []string{"", "2023 ", "v1.2 "}

// phoneLikePrefixes have the shape of the start of a phone number and can
// borrow digits from what follows ("150 2023 4111" reads as a mobile). One
// number after them must still be removed. With more, or with a landline whose
// area code completes them ("135 1962 0571 87654321"), it is ambiguous; see
// tee-server-tool-design.md §6.1.
var phoneLikePrefixes = []string{"F-150 ", "F-150 2023 ", "135 1962 ", "021 6234 ", "158 2026 "}

func TestNumberAfterPhoneLikePrefix(t *testing.T) {
	for _, pre := range phoneLikePrefixes {
		for _, a := range numberItems {
			if a == "0571 87654321" {
				continue
			}
			in := "x " + pre + a + " y"
			if got := Redact(in); len(residue(a, got.Query)) > 0 {
				t.Errorf("Redact(%q) = %q", in, got.Query)
			}
		}
	}
}

var portOf = regexp.MustCompile(`[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+:$`)

// residue reports which digit groups of item are still in out. The port of
// an address may stay ("10.0.0.5:8080 13800138000" can leave ":8080").
func residue(item, out string) []string {
	var left []string
	for _, loc := range digits.FindAllStringIndex(item, -1) {
		g := item[loc[0]:loc[1]]
		if len(g) >= 3 && strings.Contains(out, g) && !portOf.MatchString(item[:loc[0]]) {
			left = append(left, g)
		}
	}
	return left
}

// TestAdjacentNumbers puts every pair of numbers next to each other, after
// each prefix.
func TestAdjacentNumbers(t *testing.T) {
	for _, a := range numberItems {
		for _, b := range numberItems {
			for _, sep := range numberSeparators {
				in := "x " + numberPrefixes[(len(a)+len(b)+len(sep))%len(numberPrefixes)] + a + sep + b + " y"
				got := Redact(in)
				if left := residue(a+" "+b, got.Query); len(left) > 0 {
					t.Errorf("Redact(%q) = %q leaves %v", in, got.Query, left)
				}
			}
		}
	}
}

// FuzzAdjacentNumbers strings up to four numbers with filler around them and
// a separator of punctuation between them, both chosen by the fuzzer. Letters
// glued to a number are left out: "A4111…" is kept on purpose.
func FuzzAdjacentNumbers(f *testing.F) {
	f.Add(uint8(0), uint8(0), uint8(13), uint8(21), uint8(0), uint8(0), "", " ")
	f.Add(uint8(2), uint8(9), uint8(1), uint8(14), uint8(2), uint8(3), "a", "，")
	f.Fuzz(func(t *testing.T, pre, n, i, j, k, l uint8, filler, sep string) {
		// Filler made of digits builds new numbers; that is not this test.
		if strings.ContainsFunc(filler+sep, func(r rune) bool { return r >= '0' && r <= '9' || r >= 0xFF10 && r <= 0xFF19 }) ||
			len(filler) > 20 || len(sep) > 6 || sep == "" || strings.Trim(sep, " ,，;|/\n:：") != "" {
			t.Skip()
		}
		idx := []uint8{i, j, k, l}[:1+int(n)%4]
		parts := make([]string, len(idx))
		for p, x := range idx {
			parts[p] = numberItems[int(x)%len(numberItems)]
		}
		in := filler + " " + numberPrefixes[int(pre)%len(numberPrefixes)] + strings.Join(parts, sep) + " " + filler
		got := Redact(in)
		if left := residue(strings.Join(parts, " "), got.Query); len(left) > 0 {
			t.Fatalf("Redact(%q) = %q leaves %v", in, got.Query, left)
		}
	})
}
