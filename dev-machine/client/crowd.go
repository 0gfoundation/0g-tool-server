package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// globalCap is the broker's maxGlobalConcurrent in broker/config.yaml.
const globalCap = 20

// busyAnswer checks that r is the broker refusing a call because it is full:
// 429 tool_busy in the agreed error format, put down to the tool server
// (ZG-Failure-Source: upstream), so the router does not count it as a failure.
func busyAnswer(r *reply) error {
	var e struct {
		Error struct{ Message, Type, Code string } `json:"error"`
	}
	switch {
	case r.status != 429:
		return fmt.Errorf("status %d", r.status)
	case json.Unmarshal(r.body, &e) != nil:
		return fmt.Errorf("429 not in the error format: %.200s", r.body)
	case e.Error.Code != "tool_busy" || e.Error.Type != "rate_limit_error" || e.Error.Message == "":
		return fmt.Errorf("429 %s %s %q, want rate_limit_error tool_busy", e.Error.Type, e.Error.Code, e.Error.Message)
	case r.header.Get("ZG-Failure-Source") != "upstream":
		return fmt.Errorf("429 with ZG-Failure-Source %q, want upstream", r.header.Get("ZG-Failure-Source"))
	case r.header.Get("ZG-Res-Key") != "":
		return errors.New("429 with a ZG-Res-Key")
	}
	return nil
}

// crowd sends only searches and pages, more at once than the broker's global
// cap, and no files. First the cap is filled for certain: globalCap calls wait
// for a mockexa that does not answer, and calls-globalCap more must each be
// refused at once with busyAnswer. Then, with mockexa answering, waves of calls
// at once for the given time: each answer must be 200 with its signature, or
// busyAnswer; a 503 or an error in the old format fails the run.
func (c *client) crowd(ctx context.Context, calls int, duration time.Duration) error {
	if calls <= globalCap {
		return fmt.Errorf("-calls must be more than the broker's cap of %d", globalCap)
	}
	tools := []string{"web-search", "web-fetch"}
	sealedFor := map[string]*sealed{}
	for _, tool := range tools {
		input := toolBody("crowd test")
		if tool == "web-fetch" {
			input = fetchBody("https://example.com/crowd")
		}
		var err error
		if sealedFor[tool], err = c.seal(c.encPub, tool, input); err != nil {
			return err
		}
	}
	results := map[string]*outcomes{"web-search": {}, "web-fetch": {}}
	var mu sync.Mutex
	var wrong []error
	// send makes one call and counts its answer, checking a 429 in full.
	send := func(tool string, out *outcomes) {
		start := time.Now()
		r, err := c.post(ctx, sealedFor[tool], nil)
		took := time.Since(start)
		status := "no answer"
		if err == nil {
			status = strings.TrimSpace(fmt.Sprintf("%d %s", r.status, errorCode(r.body)))
			switch r.status {
			case 200:
				status = "200"
				if _, err := c.signature(ctx, r.header.Get("ZG-Res-Key")); err != nil {
					status = "200, signature failed"
				}
			case 429:
				if err := busyAnswer(r); err != nil {
					mu.Lock()
					wrong = append(wrong, fmt.Errorf("%s: %w", tool, err))
					mu.Unlock()
				}
			}
		}
		out.add(status, took)
	}
	wave := func(n int, out map[string]*outcomes) {
		var wg sync.WaitGroup
		for i := range n {
			tool := tools[i%2]
			wg.Go(func() { send(tool, out[tool]) })
		}
		wg.Wait()
	}

	// The cap filled for certain.
	if err := c.mock(ctx, "/mock/mode?mode=timeout"); err != nil {
		return err
	}
	held := map[string]*outcomes{"web-search": {}, "web-fetch": {}}
	holders := make(chan struct{})
	go func() { wave(globalCap, held); close(holders) }()
	time.Sleep(2 * time.Second) // until all have reached tool-server
	extra := map[string]*outcomes{"web-search": {}, "web-fetch": {}}
	wave(calls-globalCap, extra)
	resetErr := c.mock(ctx, "/mock/reset")
	<-holders
	fmt.Printf("%d calls waiting for Exa, then %d more at once\n", globalCap, calls-globalCap)
	for _, tool := range tools {
		held[tool].print(tool + " held")
		extra[tool].print(tool + " more")
	}
	var errs []error
	for _, tool := range tools {
		for status := range extra[tool].count {
			if status != "429 tool_busy" {
				errs = append(errs, fmt.Errorf("%s: a call past the cap answered %s, want 429 tool_busy", tool, status))
			}
		}
		// Refused at once, not queued until a held call frees a place.
		if d := extra[tool].took["429 tool_busy"]; len(d) > 0 && slices.Max(d) > time.Second {
			errs = append(errs, fmt.Errorf("%s: a call past the cap took %v to be refused", tool, slices.Max(d)))
		}
		// Held calls end as Exa's timeout does (502), or succeed on a retry after the reset.
		for status := range held[tool].count {
			if status != "200" && status != "502 tool_backend_failed" {
				errs = append(errs, fmt.Errorf("%s: a held call answered %s", tool, status))
			}
		}
	}
	if resetErr != nil {
		return errors.Join(append(errs, resetErr)...)
	}

	// Waves with mockexa answering.
	end := time.Now().Add(duration)
	waves := 0
	for ; time.Now().Before(end); waves++ {
		wave(calls, results)
	}
	fmt.Printf("%d waves of %d calls at once, half searches, half pages\n", waves, calls)
	good := 0
	for _, tool := range tools {
		results[tool].print(tool)
		good += results[tool].count["200"]
		// A broker that never gives its places back would refuse everything.
		if results[tool].count["200"] == 0 {
			errs = append(errs, fmt.Errorf("%s: not one call succeeded", tool))
		}
		for _, status := range slices.Sorted(maps.Keys(results[tool].count)) {
			if status != "200" && status != "429 tool_busy" {
				errs = append(errs, fmt.Errorf("%s: %d calls answered %s", tool, results[tool].count[status], status))
			}
		}
	}
	// Each wave has globalCap places; demand at least one success a wave.
	if good < waves {
		errs = append(errs, fmt.Errorf("%d calls succeeded in %d waves", good, waves))
	}
	return errors.Join(append(errs, wrong...)...)
}
