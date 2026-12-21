package redact

import (
	"slices"
	"sort"
	"unicode"
)

// reading is how a pass resolves digits that two items could claim. With
// avoid, a number does not take part of another one ("(415) 555-2671 4111
// 1111 1111 1111": the card is the last four groups, not "2671 4111 1111
// 1111"), and an address does not take a port or prefix length that may start
// the next number. That can be wrong, as when the other number is a chance one
// made of the card's own digits ("F-150 2023 4111 …" reads as a mobile, "150
// 2023 4111"), so where avoiding changed something both readings are tried;
// see choose. avoided records whether avoiding changed anything.
type reading struct{ avoid, avoided bool }

// maxConflicts bounds the work choose does on a query full of conflicts.
const maxConflicts = 32

// choose combines two readings of one pass. A conflict is a run of digit
// groups, or a stretch of runs joined by a number match, in which the readings
// find different numbers; each is decided on its own. A conflict keeps the
// plain reading, which is how the rules read before avoiding existed, unless
// the avoiding one does better once the query is redacted to the end: it
// leaves fewer digits of the numbers the plain reading found, which would
// leak, and failing that, as many of them and fewer digits of any kind.
// Counting to the end matters because what one reading leaves may be removed
// by the next pass. Counting the plain reading's numbers first keeps context
// the avoiding reading takes for a number ("021 6234" before "0086 138 0013
// 8000") from deciding, and a number it fails to find ("3782 822463 10005"
// after "135 1962") from going unnoticed. Matches of other rules follow the
// reading of the conflict they touch.
func choose(s, norm string, offsets []int, avoid, plain []match) []match {
	var regions []span
	for _, ms := range [][]match{avoid, plain} {
		for _, m := range ms {
			if numberRule(rules[m.rule].typ) {
				regions = append(regions, m.span)
			}
		}
	}
	// A run of digit groups is read as a whole, so conflicts in one are one.
	for _, run := range digitGroups.FindAllStringIndex(norm, -1) {
		for _, r := range regions {
			if r.start < run[1] && run[0] < r.end {
				regions = append(regions, span{run[0], run[1]})
				break
			}
		}
	}
	regions = merge(regions)

	numeric, suffix := numberBytes(s, norm, offsets, plain, avoid, plain)
	usePlain := make([]bool, len(regions))
	for i := range usePlain {
		usePlain[i] = true
	}
	score := func() [2]int {
		return settle(s, norm, offsets, pick(avoid, plain, regions, usePlain), numeric, suffix)
	}
	best, tried := score(), 0
	for i, r := range regions {
		if sameIn(avoid, plain, r) {
			continue
		}
		if tried++; tried > maxConflicts {
			break
		}
		usePlain[i] = false
		if got := score(); got[0] < best[0] || got[0] == best[0] && got[1] < best[1] {
			best = got
		} else {
			usePlain[i] = true
		}
	}
	return pick(avoid, plain, regions, usePlain)
}

// numberBytes marks the bytes of s that the number matches cover, and the
// ports and prefix lengths of addresses in any of the readings. settle does
// not count the latter as left behind: "10.0.0.5:8080 13800138000" can leave
// ":8080".
func numberBytes(s, norm string, offsets []int, numbers []match, readings ...[]match) (numeric, suffix []bool) {
	numeric, suffix = make([]bool, len(s)), make([]bool, len(s))
	mark := func(marks []bool, start, end int) {
		for k := offsets[start]; k < offsets[end]; k++ {
			marks[k] = true
		}
	}
	for _, ms := range readings {
		for _, m := range ms {
			if rules[m.rule].typ == PrivateIP {
				mark(suffix, m.end-ipSuffixLen(norm[m.start:m.end]), m.end)
			}
		}
	}
	for _, m := range numbers {
		if numberRule(rules[m.rule].typ) {
			mark(numeric, m.start, m.end)
		}
	}
	return numeric, suffix
}

// settle removes matches from s, then redacts it to the end without choosing,
// and returns the digits left that numeric marks and the digits left in all,
// leaving out those suffix marks.
func settle(s, norm string, offsets []int, matches []match, numeric, suffix []bool) [2]int {
	origin := make([]int, len(s))
	for k := range origin {
		origin[k] = k
	}
	removed := removal(matches, len(norm), nil)
	for {
		s, origin = track(s, norm, offsets, removed, origin)
		norm, offsets = normalize(s)
		ms, _ := find(norm, true)
		if len(ms) == 0 {
			break
		}
		removed = removal(ms, len(norm), nil)
	}
	var n [2]int
	for k, r := range s {
		// Only the spaces track adds have no origin, so a digit has one.
		switch {
		case !unicode.IsDigit(r), suffix[origin[k]]:
		default:
			n[1]++
			if numeric[origin[k]] {
				n[0]++
			}
		}
	}
	return n
}

// merge joins overlapping spans and returns them in order.
func merge(spans []span) []span {
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var out []span
	for _, sp := range spans {
		if n := len(out); n > 0 && sp.start < out[n-1].end {
			out[n-1].end = max(out[n-1].end, sp.end)
			continue
		}
		out = append(out, sp)
	}
	return out
}

func inside(m match, r span) bool {
	return numberRule(rules[m.rule].typ) && r.start <= m.start && m.end <= r.end
}

// sameIn reports whether both readings have the same number matches in r.
func sameIn(a, b []match, r span) bool {
	var x, y []match
	for _, m := range a {
		if inside(m, r) {
			x = append(x, m)
		}
	}
	for _, m := range b {
		if inside(m, r) {
			y = append(y, m)
		}
	}
	return slices.Equal(x, y)
}

// pick takes, in rule order, the matches of each region from the reading
// chosen for it: number matches inside it and other matches touching it
// ("pwd: F-150 2023 4111 1111 1111 1111"). Other matches come from avoid.
func pick(avoid, plain []match, regions []span, usePlain []bool) []match {
	fromPlain := func(m match) bool {
		for i, r := range regions {
			if inside(m, r) || !numberRule(rules[m.rule].typ) && m.start < r.end && r.start < m.end {
				return usePlain[i]
			}
		}
		return false
	}
	var out []match
	for _, m := range avoid {
		if !fromPlain(m) {
			out = append(out, m)
		}
	}
	for _, m := range plain {
		if fromPlain(m) {
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].rule < out[j].rule })
	return out
}
