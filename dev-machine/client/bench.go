package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"
)

var queries = []string{
	"latest stable Python release", "Go 1.25 release notes", "what is Intel TDX", "PostgreSQL 18 new features",
	"history of the Eiffel Tower", "how do tides work", "Rust async runtime comparison", "best practices for REST API versioning",
	"what is HPKE RFC 9180", "Kubernetes gateway API overview", "population of Iceland", "how to make sourdough bread",
	"SQLite write ahead log explained", "difference between TCP and QUIC", "what causes the northern lights",
	"Linux 6.12 kernel features", "Docker compose healthcheck example", "who wrote Dune", "how do solar panels work", "TLS 1.3 handshake steps",
}

var variants = []string{"", " explained", " overview", " summary", " introduction", " basics"}

func toolBody(query string) string {
	b, _ := json.Marshal(map[string]string{"query": query})
	return string(b)
}

// searchOnce sends one harmless query holding a new marker, and saves the first
// result's URL: ctl.sh scan looks for both.
func (c *client) searchOnce(ctx context.Context) error {
	marker, err := newMarker()
	if err != nil {
		return err
	}
	s, err := c.seal(c.encPub, "web-search", toolBody(marker+" weather forecast"))
	if err != nil {
		return err
	}
	r, err := c.post(ctx, s, nil)
	if err != nil {
		return err
	}
	res, err := c.check(ctx, s, r)
	if err != nil {
		return err
	}
	fmt.Printf("search: signature verified, response opened, %d results, units=%d\n", len(res.out.Results), res.units)
	if len(res.out.Results) == 0 || res.out.Results[0].URL == "" {
		return errors.New("no result, so no URL to scan for")
	}
	// Not printed: the client never shows a result.
	return record("urls", res.out.Results[0].URL)
}

// bench times three steps, one request at a time: the tool-server alone, the
// broker (which includes the tool-server), and fetching the signature. Sealing,
// opening and verifying are done by the client and not counted.
func (c *client) bench(ctx context.Context, n int) error {
	var tool, broker, signature []time.Duration
	// One unmeasured round first, so that no sample pays for connecting.
	for i := -1; i < n; i++ {
		// Two different queries per sample. The broker time includes signing the
		// session token (about 0.1 ms).
		q := queries[(i+1)%len(queries)]
		round := (i + 1) / len(queries)
		body := toolBody(q + variants[(2*round)%len(variants)])

		start := time.Now()
		status, _, reply, err := c.do(ctx, "POST", toolURL+"/tools/run", []byte(`{"model":"web-search","input":`+body+`}`), http.Header{"Content-Type": {"application/json"}})
		took := time.Since(start)
		if err != nil || status != 200 {
			return fmt.Errorf("tool-server, sample %d: status %d, code %q, %v", i+1, status, errorCode(reply), err)
		}
		if i >= 0 {
			tool = append(tool, took)
		}

		s, err := c.seal(c.encPub, "web-search", toolBody(q+variants[(2*round+1)%len(variants)]))
		if err != nil {
			return err
		}
		start = time.Now()
		r, err := c.post(ctx, s, nil)
		took = time.Since(start)
		if err != nil {
			return err
		}
		start = time.Now()
		_, err = c.signature(ctx, r.header.Get("ZG-Res-Key"))
		sigTook := time.Since(start)
		if err != nil {
			return fmt.Errorf("broker, sample %d: status %d, code %q, %v", i+1, r.status, errorCode(r.body), err)
		}
		if _, err := c.check(ctx, s, r); err != nil {
			return err
		}
		if i >= 0 {
			broker, signature = append(broker, took), append(signature, sigTook)
		}
	}
	fmt.Printf("latency in ms, %d samples each, sequential; searches sent: %d\n", n, 2*(n+1))
	fmt.Printf("%-24s %8s %8s %8s %8s\n", "", "median", "P95", "min", "max")
	show := func(name string, d []time.Duration) {
		slices.Sort(d)
		ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
		// P95 is the nearest rank.
		fmt.Printf("%-24s %8.1f %8.1f %8.1f %8.1f\n", name, (ms(d[(n-1)/2])+ms(d[n/2]))/2, ms(d[(95*n+99)/100-1]), ms(d[0]), ms(d[n-1]))
	}
	show("tool-server alone", tool)
	show("through the broker", broker)
	show("fetching the signature", signature)
	return nil
}
