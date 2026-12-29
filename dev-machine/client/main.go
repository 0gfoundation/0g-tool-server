// Command client tests a tool broker directly, without the router or gateway;
// routershim stands in for the router when a gateway is put in front.
//
//	client accept        the acceptance cases of all tools
//	client degraded      what must still work while file-parser is stopped
//	client slow          large files that are uploaded slowly
//	client parse         one PDF, to see that file-parser is reachable
//	client bench [-n N]  latency, each step on its own
//	client load [-files N] [-for D]   large files in flight, and what others notice
//	client crowd [-calls N] [-for D]  more searches and pages at once than the broker takes
//	client routershim    stands in for the router in front of the gateway (round two)
//	client loop          the gateway's tool loop, through the new gateway (round two)
//	client loopload [-calls N] [-for D] [-size B]  N tool loops in flight on the new gateway, each request B bytes
//	client wide -case K  sealed requests of 8 MB the broker must refuse unread (wide.sh)
//	client search        one search with a harmless query
//	client fetch         one page with a harmless link
//	client quote         verify the TEE quote and save it to /reports
//	client verify FILE   verify a saved quote again, elsewhere
//
// Only search and fetch run against the real Exa; the others need mockexa.
//
// It never prints a query, a result or a key: container logs may be public.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// The defaults fit compose.yml. The keys are hardhat's published test accounts.
var (
	brokerURL = env("BROKER_URL", "http://broker:3080")
	toolURL   = env("TOOL_URL", "http://tool-server:8080")
	mockURL   = env("MOCK_URL", "http://mockexa:8080")
	nginxURL  = env("NGINX_URL", "http://nginx-tool:80") // nginx.tool.conf in front of the broker
	rpcURL    = env("RPC_URL", "http://hardhat:8545")
	contract  = env("CONTRACT", "0x0165878A594ca255338adfa4d48449f69242Eb8F")
	provider  = env("PROVIDER", "0x70997970C51812dc3A010C7d01b50e0d17dc79C8")
	// Public test values: hardhat's published default accounts 2 and 3.
	listedKey  = env("CLIENT_KEY", "5de4111afa1a4b94908f83103eb1f1706367c2e68ca870fc3fb9a804cdab365a")
	otherKey   = "7c852118294e51e653712a81e05800f419141751be58f605c371e15141b007a6" // account 3, not in the whitelist, no funds; ctl.sh greps for its address
	reportsDir = env("REPORTS", "/reports")
)

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: client accept|degraded|slow|edge|edge-latency|edge-hang|edge-idle|edge-nginx|edge-public|usage-metrics|parse|bench|load|crowd|routershim|loop|loopload|wide|search|fetch|quote|verify")
		os.Exit(2)
	}
	// Every command but routershim, which serves until it is stopped, ends in 10 minutes.
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if os.Args[1] != "routershim" {
		ctx, cancel = context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
	}
	if err := run(ctx, os.Args[1], os.Args[2:]); err != nil {
		fmt.Println("FAILED:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	n := fs.Int("n", 20, "samples per step, 20 or more")
	files := fs.Int("files", 4, "large files in flight")
	calls := fs.Int("calls", 30, "searches and pages at once, past the broker's cap")
	size := fs.Int("size", 0, "loopload: each request this many bytes, padded in the system message (0: as small as it is)")
	duration := fs.Duration("for", 20*time.Second, "how long to keep up the load")
	kind := fs.String("case", "", "wide: baseline, members or fields")
	_ = fs.Parse(args)
	if cmd == "bench" && *n < 20 {
		return fmt.Errorf("-n must be 20 or more")
	}
	if os.Getenv("EXA") == "real" {
		switch cmd {
		// routershim would pass real searches through uncounted: not with the real Exa.
		case "accept", "degraded", "slow", "parse", "bench", "load", "crowd", "routershim", "loop", "loopload", "wide",
			"edge", "edge-latency", "edge-hang", "edge-idle", "edge-nginx", "edge-public":
			return fmt.Errorf("%s needs mockexa, not the real Exa", cmd)
		case "search", "fetch":
			if err := spendBudget(); err != nil {
				return err
			}
		}
	}

	if cmd == "routershim" {
		return routershim(ctx, env("SHIM_LISTEN", ":8080"), env("UPSTREAM_MOCK_URL", "http://mockupstream:8080"))
	}
	if cmd == "verify" {
		reply, err := os.ReadFile(fs.Arg(0))
		if err != nil {
			return err
		}
		_, err = verifyTDX(reply, true)
		return err
	}

	// The broker's usage-write failure counters, from /metrics: no session needed.
	if cmd == "usage-metrics" {
		return usageMetrics(ctx)
	}

	// From client-outside, which reaches nginx-tool only: no broker to connect to.
	if cmd == "edge-public" {
		return (&client{http: &http.Client{Timeout: 30 * time.Second}}).edgePublic(ctx)
	}

	c, err := connect(ctx, cmd == "quote")
	if err != nil {
		return err
	}
	switch cmd {
	case "accept":
		return c.accept(ctx)
	case "bench":
		return c.bench(ctx, *n)
	case "degraded":
		return c.degraded(ctx)
	case "slow":
		return c.slow(ctx)
	case "edge":
		return c.edge(ctx)
	case "edge-latency":
		return c.edgeLatency(ctx, *n, 2*time.Second)
	case "edge-hang":
		return c.edgeHang(ctx)
	case "edge-idle":
		return c.edgeIdle(ctx, []time.Duration{35 * time.Second, 65 * time.Second, 95 * time.Second})
	case "edge-nginx":
		return c.edgeNginx(ctx)
	case "parse":
		return c.parseOnce(ctx)
	case "load":
		return c.load(ctx, *files, *duration)
	case "crowd":
		return c.crowd(ctx, *calls, *duration)
	case "loopload":
		if err := modelTraces(ctx, true); err != nil {
			return err
		}
		defer modelTraces(context.WithoutCancel(ctx), false)
		return c.loopLoad(ctx, *calls, *duration, *size)
	case "wide":
		return c.wide(ctx, *kind)
	case "loop":
		t, err := c.newSuite(ctx)
		if err != nil {
			return err
		}
		// The model rounds' traces only while the loop cases run (routershim):
		// the compare passes need them off.
		if err := modelTraces(ctx, true); err != nil {
			return err
		}
		defer modelTraces(context.WithoutCancel(ctx), false)
		t.loop()
		return t.done()
	case "search":
		return c.once(ctx, "web-search")
	case "fetch":
		return c.once(ctx, "web-fetch")
	case "quote":
		return nil
	}
	return fmt.Errorf("unknown command %q", cmd)
}
