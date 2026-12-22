// Command client tests a tool broker directly, without the router or gateway.
//
//	client accept        the acceptance cases; needs mockexa behind the tool-server
//	client bench [-n N]  latency, each step on its own; also needs mockexa
//	client search        one search with a harmless query; the only one for real Exa
//	client quote         verify the TEE quote and save it to /reports
//	client verify FILE   verify a saved quote again, elsewhere
//
// It never prints a query, a result or a key: container logs may be public.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"
)

// The defaults fit compose.yml. The keys are hardhat's published test accounts.
var (
	brokerURL  = env("BROKER_URL", "http://broker:3080")
	toolURL    = env("TOOL_URL", "http://tool-server:8080")
	mockURL    = env("MOCK_URL", "http://mockexa:8080")
	rpcURL     = env("RPC_URL", "http://hardhat:8545")
	contract   = env("CONTRACT", "0x0165878A594ca255338adfa4d48449f69242Eb8F")
	provider   = env("PROVIDER", "0x70997970C51812dc3A010C7d01b50e0d17dc79C8")
	listedKey  = env("CLIENT_KEY", "5de4111afa1a4b94908f83103eb1f1706367c2e68ca870fc3fb9a804cdab365a")
	otherKey   = "7c852118294e51e653712a81e05800f419141751be58f605c371e15141b007a6" // account 3, not in the whitelist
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
		fmt.Fprintln(os.Stderr, "usage: client accept|bench|search|quote|verify")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := run(ctx, os.Args[1], os.Args[2:]); err != nil {
		fmt.Println("FAILED:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	n := fs.Int("n", 20, "samples per step, 20 or more")
	_ = fs.Parse(args)
	if cmd == "bench" && *n < 20 {
		return fmt.Errorf("-n must be 20 or more")
	}
	if os.Getenv("EXA") == "real" {
		switch cmd {
		case "accept", "bench":
			return fmt.Errorf("%s needs mockexa, not the real Exa", cmd)
		case "search":
			if err := spendBudget(); err != nil {
				return err
			}
		}
	}

	if cmd == "verify" {
		reply, err := os.ReadFile(fs.Arg(0))
		if err != nil {
			return err
		}
		_, err = verifyTDX(reply, true)
		return err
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
	case "search":
		return c.searchOnce(ctx)
	case "quote":
		return nil
	}
	return fmt.Errorf("unknown command %q", cmd)
}
