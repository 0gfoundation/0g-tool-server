package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// metricsKey is the broker's monitor.metricsReader on this test stack: public,
// being in this repository. broker/config.yaml names its address. Test only:
// never set its address as a real broker's reader.
const metricsKey = "2b0b4b2a1b1d7a3c5e9f8d6c4b2a0918273645546372819a0b1c2d3e4f506172"

// metricsToken is the Authorization the broker's /metrics takes: the reader's
// EIP-191 signature of "0g-metrics:<provider>:<expiry>".
func metricsToken(key, provider string, expiry time.Time) string {
	raw, err := hex.DecodeString(key)
	if err != nil {
		panic("bad test key")
	}
	priv := secp256k1.PrivKeyFromBytes(raw)
	exp := expiry.Unix()
	msg := fmt.Sprintf("0g-metrics:%s:%d", strings.ToLower(provider), exp)
	digest := keccak(append([]byte(fmt.Sprintf("\x19Ethereum Signed Message:\n%d", len(msg))), msg...))
	compact := ecdsa.SignCompact(priv, digest, false) // V, R, S
	signature := append(bytes.Clone(compact[1:]), compact[0])
	return fmt.Sprintf("Bearer %d.0x%s", exp, hex.EncodeToString(signature))
}

// usageMetrics prints broker_tool_usage_write_failures_total by outcome, one
// "outcome value" a line, as ctl.sh reads them. A missing series is an error:
// the broker exports all three from the start.
func usageMetrics(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, brokerURL+"/metrics", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", metricsToken(metricsKey, provider, time.Now().Add(time.Minute)))
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/metrics answered %d", resp.StatusCode)
	}
	got := map[string]string{}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		name, rest, ok := strings.Cut(line, "{")
		if !ok || name != "broker_tool_usage_write_failures_total" {
			continue
		}
		labels, value, ok := strings.Cut(rest, "} ")
		if !ok {
			continue
		}
		for _, l := range strings.Split(labels, ",") {
			if o, ok := strings.CutPrefix(l, `outcome="`); ok {
				if _, err := strconv.ParseFloat(value, 64); err != nil {
					return fmt.Errorf("metric %q: %v", line, err)
				}
				got[strings.TrimSuffix(o, `"`)] = value
			}
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	for _, o := range []string{"retried", "dropped", "stalled"} {
		v, ok := got[o]
		if !ok {
			return fmt.Errorf("no broker_tool_usage_write_failures_total{outcome=%q}", o)
		}
		fmt.Println(o, v)
	}
	return nil
}
