package main

import "testing"

func TestLoopLoadPadding(t *testing.T) {
	a := ask{stream: true, tools: []string{"0g:web_search"}, user: "what is the weather?\nMOCKTOOL 1 web_search {\"query\":\"k weather\"}"}
	base := len(a.body())
	for _, size := range []int{base + 40, 10480000} {
		b, err := padTo(a, size)
		if err != nil || len(b.body()) != size {
			t.Fatalf("size %d: got %d, %v", size, len(b.body()), err)
		}
	}
	// The smallest padding, one "a", and anything below it.
	if b, err := padTo(a, base+32); err != nil || b.system != "a" {
		t.Fatalf("base+32: %q, %v", b.system, err)
	}
	if _, err := padTo(ask{anthropic: true, user: "x"}, 1000); err == nil {
		t.Fatal("a messages request padded")
	}
	for _, size := range []int{base, base + 31} {
		if _, err := padTo(a, size); err == nil {
			t.Fatalf("size %d: padded", size)
		}
	}
}

func TestLoopCaps(t *testing.T) {
	for _, tc := range []struct {
		all, per string
		ok       bool
	}{
		{"64", "16", true}, {"8", "0", true}, {"0", "16", false}, {"-1", "0", false},
		{"64", "-1", false}, {"", "16", false}, {"64", "", false}, {"64", "16 5", false}, {"6x", "1", false},
	} {
		t.Setenv("LOOP_CAP", tc.all)
		t.Setenv("LOOP_PER_CALLER", tc.per)
		if _, _, err := loopCaps(); (err == nil) != tc.ok {
			t.Errorf("%q %q: %v", tc.all, tc.per, err)
		}
	}
}
