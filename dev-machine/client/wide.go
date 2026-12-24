package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/0gfoundation/0g-pc-e2ee/protocol/wire"
)

// wideSize is what each request wide sends adds to a sealed search. A broker
// that decoded what it must only count or skip would hold many times this
// (some 19x for many members, more for a sealed_fields of empty names), well
// past wide.sh's limit of 50 MiB.
const wideSize = 8 << 20

// wide sends, five times, one kind of sealed search of about 8 MB that the
// broker must refuse, and prints the median time to the answer. The kinds:
//
//	baseline  one string member of 8 MB beside the ciphertext: refused for its
//	          size, after a read and a decode (what the others are compared with)
//	members   some 700,000 members: refused for their count, without decoding them
//	fields    a sealed_fields of some 2.8 million empty names: refused for the
//	          size, without decoding the names
//
// wide.sh runs each kind on its own and samples the broker's memory meanwhile.
func (c *client) wide(ctx context.Context, kind string) error {
	t, err := c.newSuite(ctx)
	if err != nil {
		return err
	}
	input := toolBody(t.kept + " weather")
	var (
		build          func() ([]byte, error)
		prefix, saying string
	)
	switch kind {
	case "baseline":
		build = func() ([]byte, error) {
			return c.sealedBody(input, func(env wire.Request, _ map[string]json.RawMessage) {
				env["pad"], _ = json.Marshal(strings.Repeat("a", wideSize))
			}, nil)
		}
		prefix, saying = "e2ee: unseal request: tool request carries ", "outside its ciphertext"
	case "members":
		build = func() ([]byte, error) {
			return c.sealedBody(input, nil, func(int) string { return fillersOf(wideSize) })
		}
		prefix = "e2ee: sealed tool request has more than 16384 top-level members; at most 16 KiB is allowed outside its ciphertext"
	case "fields":
		build = func() ([]byte, error) {
			return c.sealedBody(input, func(_ wire.Request, e2ee map[string]json.RawMessage) {
				names := e2ee["sealed_fields"]
				if len(names) < 2 || names[len(names)-1] != ']' {
					return // not an array: the request stays small, and the check below fails
				}
				// Empty names: the most entries per byte.
				e2ee["sealed_fields"] = append(append(names[:len(names)-1:len(names)-1], strings.Repeat(`,""`, wideSize/3)...), ']')
			}, nil)
		}
		prefix, saying = "e2ee: unseal request: tool request carries ", "outside its ciphertext"
	default:
		return fmt.Errorf("wide: -case baseline|members|fields, not %q", kind)
	}
	var took []time.Duration
	t.test("broker: wide "+kind+": 400 e2ee:, nothing run, 5 times", func() error {
		body, err := build()
		if err != nil {
			return err
		}
		// All five are sent even after a wrong answer, so that wide.sh can
		// still report the time and the memory.
		var wrong error
		for range 5 {
			start := time.Now()
			r, err := t.c.post(t.ctx, &sealed{body: body}, nil)
			if err != nil {
				return err
			}
			took = append(took, time.Since(start))
			if err := oldRefusal(r, prefix, saying); err != nil && wrong == nil {
				wrong = err
			}
		}
		fmt.Printf("       request %d bytes, answered in %v\n", len(body), took)
		if wrong != nil {
			return wrong
		}
		return t.backendCalls(0)
	})
	if len(took) == 5 {
		sorted := slices.Sorted(slices.Values(took))
		// wide.sh reads this line.
		fmt.Printf("median_ms %d\n", sorted[2].Milliseconds())
	}
	return t.done()
}

// fillersOf is members ,"k<i>":0, each name once, of about size bytes.
func fillersOf(size int) string {
	var b strings.Builder
	b.Grow(size + 16)
	for i := 0; b.Len() < size; i++ {
		fmt.Fprintf(&b, `,"k%d":0`, i)
	}
	return b.String()
}
