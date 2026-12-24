package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// outcomes counts the answers to one kind of call.
type outcomes struct {
	mu    sync.Mutex
	count map[string]int
	took  map[string][]time.Duration
}

func (o *outcomes) add(status string, took time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.count == nil {
		o.count, o.took = map[string]int{}, map[string][]time.Duration{}
	}
	o.count[status]++
	o.took[status] = append(o.took[status], took)
}

// check fails on answers that no load explains, or if none was good.
func (o *outcomes) check(tool string, loaded, needGood bool) error {
	for status := range o.count {
		// A signature must never be refused: the call has run and been paid for.
		busy := loaded && status == "429 tool_busy"
		if status != "200" && !busy {
			return fmt.Errorf("%s: unexpected answer: %s", tool, status)
		}
	}
	if needGood && o.count["200"] == 0 {
		return fmt.Errorf("%s: not one call succeeded", tool)
	}
	return nil
}

func (o *outcomes) print(name string) {
	for _, status := range slices.Sorted(maps.Keys(o.count)) {
		d := o.took[status]
		fmt.Printf("  %-12s %-24s %5d calls  median %8.1f  P95 %8.1f  max %8.1f ms\n", name, status, o.count[status], median(d), p95(d), ms(slices.Max(d)))
	}
}

// load keeps a number of large files in flight for a while and meanwhile sends
// a search and a page every 200 ms, whether or not the last was answered. It
// shows what the other tools notice when files fill the broker or the tool
// server: 429 tool_busy is either without a free place (on a tool service the
// broker refuses with it too, never 503). Replies are counted, not opened: that would load this machine too.
func (c *client) load(ctx context.Context, files int, duration time.Duration) error {
	big, err := c.seal(c.encPub, "file-parse", fileBody("load.pdf", bigPDF("a line of text", 200, maxFile-400_000)))
	if err != nil {
		return err
	}
	light := map[string]*sealed{}
	for tool, input := range map[string]string{"web-search": toolBody("load test"), "web-fetch": fetchBody("https://example.com/load")} {
		if light[tool], err = c.seal(c.encPub, tool, input); err != nil {
			return err
		}
	}
	results := map[string]*outcomes{"file-parse": {}, "web-search": {}, "web-fetch": {}}
	send := func(s *sealed) (ok bool) {
		start := time.Now()
		r, err := c.post(ctx, s, nil)
		status := "no answer"
		if err == nil {
			status = strings.TrimSpace(fmt.Sprintf("%d %s", r.status, errorCode(r.body)))
		}
		took := time.Since(start)
		// A caller has to fetch the signature too, or cannot use the answer.
		if status == "200" {
			if _, err := c.signature(ctx, r.header.Get("ZG-Res-Key")); err != nil {
				status = "200, signature failed"
				var refused statusError
				if errors.As(err, &refused) {
					status = fmt.Sprintf("200, signature %d", int(refused))
				}
			}
		}
		results[s.tool].add(status, took)
		return err == nil && r.status == 200
	}

	var wg sync.WaitGroup
	end := time.Now().Add(duration)
	for range files {
		wg.Go(func() {
			for time.Now().Before(end) {
				if !send(big) {
					time.Sleep(time.Second) // as a client that was refused should
				}
			}
		})
	}
	for time.Now().Before(end) {
		for _, s := range light {
			wg.Go(func() { send(s) })
		}
		time.Sleep(200 * time.Millisecond)
	}
	wg.Wait()
	fmt.Printf("%d files of %.1f MiB (sealed) in flight for %v\n", files, float64(len(big.body))/(1<<20), duration)
	for _, tool := range slices.Sorted(maps.Keys(results)) {
		results[tool].print(tool)
	}
	// The cap on files is there so that searches and pages get through: any
	// answer to them but 200 while files are in flight (a 503, or a 429 from a
	// full broker) is a goal missed, not an error of the run. It is reported
	// apart, and load.sh carries on with the next level before it fails.
	for _, tool := range []string{"web-search", "web-fetch"} {
		for _, status := range slices.Sorted(maps.Keys(results[tool].count)) {
			if n := results[tool].count[status]; files > 0 && status != "200" {
				fmt.Printf("GOAL MISSED  %s: %d calls answered %s while files were in flight\n", tool, n, status)
			}
		}
	}
	return errors.Join(results["file-parse"].check("file-parse", true, files > 0),
		results["web-search"].check("web-search", files > 0, files == 0), results["web-fetch"].check("web-fetch", files > 0, files == 0))
}
