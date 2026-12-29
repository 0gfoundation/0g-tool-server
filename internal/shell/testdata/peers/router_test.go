package contract

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

type toShell struct{}

func (toShell) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = "http", os.Getenv("PEERS_ADDR")
	return http.DefaultTransport.RoundTrip(r)
}

// TestToolShell is the router's check of the exchange that the gateway's test
// has made. The signature comes from tool-shell.
func TestToolShell(t *testing.T) {
	b, err := os.ReadFile(os.Getenv("PEERS_EXCHANGE"))
	if err != nil {
		t.Fatal(err)
	}
	var x struct{ Request, Response, Signer, Key string }
	if err := json.Unmarshal(b, &x); err != nil {
		t.Fatal(err)
	}
	verify := func(signer, response, key string) (int64, error) {
		p := common.HexToAddress("0x0123456789abcdef0123456789abcdef01234567")
		rp := readerWithCachedService(t, p, &OnChainService{Provider: p, Model: "web-search", TeeSignerAcknowledged: true, TeeSignerAddress: common.HexToAddress(signer),
			URL: "https://00112233445566778899aabbccddeeff00112233-3080.dstack-pha-prod5.phala.network"})
		rp.httpClient = &http.Client{Transport: toShell{}}
		return rp.VerifyToolResponse(context.Background(), ToolExchange{ProviderAddress: p.Hex(), ChatID: key, Tool: "web-search", MaxUnits: 1,
			RequestBody: []byte(x.Request), ResponseBody: []byte(response)})
	}
	if units, err := verify(x.Signer, x.Response, x.Key); err != nil || units != 1 {
		t.Fatalf("units = %d, %v", units, err)
	}
	if _, err := verify("0x00000000000000000000000000000000000000aa", x.Response, x.Key); err == nil {
		t.Error("another signer is accepted")
	}
	changed := strings.Replace(x.Response, `"units":1`, `"units":0`, 1)
	if _, err := verify(x.Signer, changed, x.Key); err == nil || changed == x.Response {
		t.Error("changed units are accepted")
	}
	if _, err := verify(x.Signer, x.Response, "unknown"); err == nil {
		t.Error("accepted without a signature")
	}
}
