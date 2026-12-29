package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// loopCaps are the gateway's tool-loop caps as ctl.sh up gave them to it
// (compose.gateway.yml): at most capAll loops at once, perCaller of them from
// one API key (0: no such cap).
func loopCaps() (capAll, perCaller int, err error) {
	capAll, err1 := strconv.Atoi(os.Getenv("LOOP_CAP"))
	perCaller, err2 := strconv.Atoi(os.Getenv("LOOP_PER_CALLER"))
	if err1 != nil || err2 != nil || capAll < 1 || perCaller < 0 {
		return 0, 0, fmt.Errorf("LOOP_CAP and LOOP_PER_CALLER (from ctl.sh up gateway) are not set or not valid: %q %q",
			os.Getenv("LOOP_CAP"), os.Getenv("LOOP_PER_CALLER"))
	}
	return capAll, perCaller, nil
}

// loopLoad keeps n tool loops in flight on a gateway (GATEWAY_URL; gwload
// gives gateway-search) for a while: each a streamed chat whose model searches
// once, then answers. The n are spread over API keys so that no key has more
// than the per-caller cap. First all n start at once, after a quiet moment;
// then each worker sends one after another. Up to the gateway's cap every loop
// must succeed; past it the excess is refused at once with 503 tool_loop_busy
// and Retry-After, and some must be. Nothing else may fail. With a per-caller
// cap below the gateway's, one key also starts a few loops past its own cap at
// once: exactly the cap succeed, the rest 429 tool_loop_caller_limit with
// Retry-After. It prints the answers by status, with the time to the first
// byte and to the first text of the answer.
func (c *client) loopLoad(ctx context.Context, n int, duration time.Duration, size int) error {
	if n < 1 || size < 0 {
		return fmt.Errorf("loopload: -calls must be above 0 and -size not below 0")
	}
	loopCap, perCaller, err := loopCaps()
	if err != nil {
		return err
	}
	t, err := c.newSuite(ctx)
	if err != nil {
		return err
	}
	// callerOf is worker i's API key: perCaller workers to a key.
	callerOf := func(i int) string {
		if perCaller == 0 {
			return ""
		}
		return fmt.Sprintf("-%d", i/perCaller)
	}
	a := ask{stream: true, tools: []string{"0g:web_search"},
		user: fmt.Sprintf("what is the weather?\nMOCKTOOL 1 web_search {\"query\":\"%s weather\"}", t.kept)}
	statusOf := func(ans loopAnswer, err error) string {
		status := fmt.Sprint(ans.status)
		switch {
		case err != nil:
			return "error"
		case ans.status == 200 && (ans.code != "" || !ans.ended || !oneSearchTraced(ans)):
			return "200 incomplete"
		case ans.status != 200 && ans.code != "":
			status += " " + ans.code
		}
		if (ans.status == 503 || ans.status == 429) && ans.header.Get("Retry-After") == "" {
			status += " without Retry-After"
		}
		return status
	}
	// Padded to size bytes with a system message the model does not read, so
	// that every request, and every round the gateway sends on, carries it.
	if size > 0 {
		if a, err = padTo(a, size); err != nil {
			return err
		}
		a.raw = a.body() // the same for every loop: the key is a header
		fmt.Printf("each request %d bytes; the counts at once are not checked: a large upload is still being read when an early loop ends and frees its place\n", size)
	}
	exact := size == 0
	const busy, callerBusy = "503 tool_loop_busy", "429 tool_loop_caller_limit"
	var missed []string
	miss := func(f string, args ...any) { missed = append(missed, fmt.Sprintf(f, args...)) }

	var wg sync.WaitGroup
	// One key past its own cap, while the gateway has room for all of them.
	switch {
	case perCaller == 0:
		fmt.Println("no per-caller cap: not tested")
	case perCaller >= loopCap:
		fmt.Printf("per-caller cap %d not below the gateway's %d: not tested\n", perCaller, loopCap)
	case !exact:
		fmt.Println("per-caller cap: tested only without -size")
	default:
		k := min(perCaller+4, loopCap)
		time.Sleep(2 * time.Second)
		one := make([]string, k)
		for i := range k {
			wg.Add(1)
			go func() { defer wg.Done(); b := a; b.caller = "-one"; one[i] = statusOf(sendAsk(t, b)) }()
		}
		wg.Wait()
		byStatus := map[string]int{}
		for _, s := range one {
			byStatus[s]++
		}
		fmt.Printf("%d tool loops from one key at once (its cap %d): %v\n", k, perCaller, byStatus)
		if byStatus["200"] != perCaller || byStatus[callerBusy] != k-perCaller {
			miss("%d loops from one key with a cap of %d: %v, want %d 200 and the rest %s", k, perCaller, byStatus, perCaller, callerBusy)
		}
	}

	// The wave: n at once, nothing else in flight.
	time.Sleep(2 * time.Second)
	wave := make([]string, n)
	for i := range n {
		wg.Add(1)
		go func() { defer wg.Done(); b := a; b.caller = callerOf(i); wave[i] = statusOf(sendAsk(t, b)) }()
	}
	wg.Wait()
	byStatus := map[string]int{}
	for _, s := range wave {
		byStatus[s]++
	}
	fmt.Printf("%d tool loops started at once: %v\n", n, byStatus)
	for s, k := range byStatus {
		if s != "200" && (s != busy || n <= loopCap) {
			miss("%d of %d loops started at once answered %s", k, n, s)
		}
	}
	if exact && n > loopCap && byStatus["200"] != loopCap {
		miss("%d of %d loops started at once succeeded, want the cap, %d", byStatus["200"], n, loopCap)
	}

	// Back to back, for a while.
	time.Sleep(2 * time.Second)
	var firstByte, firstText outcomes
	end := time.Now().Add(duration)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b := a
			b.caller = callerOf(i)
			for time.Now().Before(end) {
				ans, err := sendAsk(t, b)
				status := statusOf(ans, err)
				firstByte.add(status, ans.firstByte)
				if status == "200" {
					firstText.add(status, ans.firstText)
				}
				if ans.status == 503 || ans.status == 429 || err != nil {
					time.Sleep(time.Second) // as Retry-After says, more or less; and not spinning on a gateway that is gone
				}
			}
		}()
	}
	wg.Wait()
	fmt.Printf("%d tool loops in flight for %v\n", n, duration)
	firstByte.print("first byte")
	firstText.print("first text")
	for status, k := range firstByte.count {
		switch {
		case status == "200":
		case status == busy && n > loopCap:
		case status == busy:
			miss("%d loops answered %s with %d in flight, at most the cap", k, status, n)
		default:
			miss("%d loops answered %s", k, status)
		}
	}
	if firstByte.count["200"] == 0 {
		miss("not one loop succeeded")
	}
	if n > loopCap && firstByte.count[busy] == 0 {
		miss("%d in flight, past the cap of %d, and none refused", n, loopCap)
	}
	for _, m := range missed {
		fmt.Println("GOAL MISSED  " + m)
	}
	return nil
}

// padTo gives a, a chat with no system message, one of "a"s that makes its
// body exactly size bytes.
func padTo(a ask, size int) (ask, error) {
	const sys = `{"role":"system","content":""},`
	base := len(a.body())
	if a.anthropic || a.system != "" || size <= base+len(sys) {
		return a, fmt.Errorf("loopload: cannot pad a %d-byte request to %d bytes", base, size)
	}
	a.system = strings.Repeat("a", size-base-len(sys))
	if got := len(a.body()); got != size {
		return a, fmt.Errorf("loopload: padded the request to %d bytes, not %d", got, size)
	}
	return a, nil
}

// oneSearchTraced reports whether a streamed answer of a loop that ran one
// search says so as contract 5.7 does: no x_0g_tools, and an x_0g_trace in its
// place whose billing has that search's fee (20000, routershim's) in
// web_search_cost. The rest of the sum needs the request alone, which a load
// does not have: the loop cases check it.
func oneSearchTraced(a loopAnswer) bool {
	return !a.listed && a.traceLast && a.trace != nil && a.trace.Billing != nil && a.trace.Billing.WebSearchCost == "20000"
}
