package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/pdfgen"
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

// once sends one harmless call holding a new marker, and saves the first URL of
// the result, or the link: ctl.sh scan looks for both.
func (c *client) once(ctx context.Context, tool string) error {
	marker, err := newMarker()
	if err != nil {
		return err
	}
	link := "https://example.com/?q=" + marker
	input := toolBody(marker + " weather forecast")
	if tool == "web-fetch" {
		input = fetchBody(link)
	}
	s, err := c.seal(c.encPub, tool, input)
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
	fmt.Printf("%s: signature verified, response opened, %d bytes of output, units=%d\n", tool, len(res.opened["output"]), res.units)
	if tool == "web-search" {
		if len(res.out.Results) == 0 || res.out.Results[0].URL == "" {
			return errors.New("no result, so no URL to scan for")
		}
		link = res.out.Results[0].URL
	}
	// Not printed: the client never shows a result.
	return record("urls", link)
}

// workload is one kind of call to time. input makes the i-th one.
type workload struct {
	name, tool string
	input      func(i int) string
}

func workloads() []workload {
	file := func(name string, pages, size int) workload {
		var body string // made once: the client's own time is not measured
		return workload{name, "file-parse", func(int) string {
			if body == "" {
				if size > 0 {
					body = fileBody("bench.pdf", bigPDF("a line of text", pages, size))
				} else {
					page := strings.TrimSuffix(strings.Repeat("The quick brown fox jumps over the lazy dog.\n", 20), "\n")
					body = fileBody("bench.pdf", pdfgen.Text(slices.Repeat([]string{page}, pages)...))
				}
			}
			return body
		}}
	}
	return []workload{
		// The two calls of a sample differ, and none repeats below 60 samples.
		{"web-search", "web-search", func(i int) string {
			return toolBody(queries[i/2%len(queries)] + variants[(i%2+i/2/len(queries)*2)%len(variants)])
		}},
		{"web-fetch", "web-fetch", func(i int) string { return fetchBody(fmt.Sprintf("https://example.com/page/%d", i)) }},
		file("file, 1 page", 1, 0),
		file("file, 50 pages", 50, 0),
		file("file, 200 pages", 200, 0),
		file("file, 10 pages, 7 MiB", 10, maxFile-200_000),
	}
}

// bench times three steps of every kind of call, one request at a time: the
// tool server alone, the broker (which includes the tool server), and fetching
// the signature. Sealing, opening and verifying are done by the client and not
// counted. The broker time includes signing the session token (about 0.1 ms).
func (c *client) bench(ctx context.Context, n int) error {
	fmt.Printf("latency in ms, %d samples each, one request at a time; mockexa answers at once, so without Exa's own time\n", n)
	fmt.Printf("%-24s %17s %17s %17s\n%-24s %8s %8s %8s %8s %8s %8s\n", "", "tool server alone", "through broker", "signature",
		"", "median", "P95", "median", "P95", "median", "P95")
	for _, w := range workloads() {
		var tool, broker, signature []time.Duration
		// One unmeasured round first, so that no sample pays for connecting.
		for i := -1; i < n; i++ {
			body := `{"tool":"` + w.tool + `","input":` + w.input(2*(i+1)) + `}`
			start := time.Now()
			status, _, reply, err := c.do(ctx, "POST", toolURL+"/tools/run", []byte(body), http.Header{"Content-Type": {"application/json"}})
			toolTook := time.Since(start)
			if err != nil || status != 200 {
				return fmt.Errorf("%s, tool server, sample %d: status %d, code %q, %v", w.name, i+1, status, errorCode(reply), err)
			}

			s, err := c.seal(c.encPub, w.tool, w.input(2*(i+1)+1))
			if err != nil {
				return err
			}
			start = time.Now()
			r, err := c.post(ctx, s, nil)
			brokerTook := time.Since(start)
			if err != nil {
				return err
			}
			start = time.Now()
			_, err = c.signature(ctx, r.header.Get("ZG-Res-Key"))
			sigTook := time.Since(start)
			if err != nil {
				return fmt.Errorf("%s, broker, sample %d: status %d, code %q, %v", w.name, i+1, r.status, errorCode(r.body), err)
			}
			if _, err := c.check(ctx, s, r); err != nil {
				return err
			}
			if i >= 0 {
				tool, broker, signature = append(tool, toolTook), append(broker, brokerTook), append(signature, sigTook)
			}
		}
		fmt.Printf("%-24s", w.name)
		for _, d := range [][]time.Duration{tool, broker, signature} {
			fmt.Printf(" %8.1f %8.1f", median(d), p95(d))
		}
		fmt.Println()
	}
	return nil
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func median(d []time.Duration) float64 {
	d = slices.Sorted(slices.Values(d))
	return (ms(d[(len(d)-1)/2]) + ms(d[len(d)/2])) / 2
}

// p95 is the nearest rank.
func p95(d []time.Duration) float64 {
	return ms(slices.Sorted(slices.Values(d))[(95*len(d)+99)/100-1])
}
