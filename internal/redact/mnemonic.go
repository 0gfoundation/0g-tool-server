package redact

import (
	_ "embed"
	"regexp"
	"strings"
	"unicode"
)

//go:embed bip39_english.txt
var bip39English string

var bip39 = func() map[string]bool {
	m := make(map[string]bool, 2048)
	for _, w := range strings.Fields(bip39English) {
		m[w] = true
	}
	return m
}()

const (
	minMnemonicWords = 12
	// maxMnemonicGap is the longest separator between two words, in bytes:
	// enough for a numbered list or an indented JSON array.
	maxMnemonicGap = 16
)

// word is Latin only, so a phrase written right against Chinese text still
// splits into its words.
var word = regexp.MustCompile(`\p{Latin}+`)

// breaksRun reports whether the text between two words is more than a
// separator.
func breaksRun(gap string) bool {
	return len(gap) > maxMnemonicGap || strings.ContainsFunc(gap, func(r rune) bool { return r == 0 || unicode.IsLetter(r) })
}

// Only the English list is used; phrases in other languages are kept.
//
// The checksum is not verified, so a phrase with words out of order is still
// caught; one with a word that is not in the list is not. Sentences do not
// reach twelve in a row (the list has no "the", "of", "to", "is"); a bare list
// of common nouns can.
func findMnemonics(s string) []span {
	var out []span
	var run span
	n := 0
	flush := func() {
		if n >= minMnemonicWords {
			out = append(out, run)
		}
		n = 0
	}
	for _, loc := range word.FindAllStringIndex(s, -1) {
		w := span{loc[0], loc[1]}
		if !bip39[strings.ToLower(s[w.start:w.end])] {
			flush()
			continue
		}
		if n > 0 && breaksRun(s[run.end:w.start]) {
			flush()
		}
		if n == 0 {
			run.start = w.start
		}
		run.end = w.end
		n++
	}
	flush()
	return out
}
