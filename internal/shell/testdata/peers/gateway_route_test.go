package route

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-pc-e2ee/client/core"
	"github.com/0gfoundation/0g-pc-e2ee/client/dcap"
	"github.com/0gfoundation/0g-pc-e2ee/client/evidence"
	"github.com/0gfoundation/0g-pc-e2ee/client/sig"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/attest"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/crypto"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/wire"
)

// toShell sends the requests for the attested origin to the shell under test.
type toShell struct{}

func (toShell) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = "http", os.Getenv("PEERS_ADDR")
	return http.DefaultTransport.RoundTrip(r)
}

// TestToolShell is the gateway's side of an exchange with tool-shell: the checks
// of the quote but for DCAP, which needs TDX, then a call and its signature.
func TestToolShell(t *testing.T) {
	const address = "0x000000019ca703412a4823a3892cfaa63b20f9c9"
	const origin = "https://00112233445566778899aabbccddeeff00112233-3080.dstack-pha-prod5.phala.network"
	ctx := context.Background()
	lines := NewTeeLines(dcap.Config{}, nil)
	lines.client.Transport = toShell{}
	lines.publishCatalog(map[string]string{address: origin}, nil)
	line := lines.current[address]
	if line == nil {
		t.Fatal("teeOrigin refuses the endpoint")
	}
	q, err := line.verifier.fetchQuote(ctx, origin+"/v1/quote?legacy=false")
	if err != nil {
		t.Fatal(err)
	}
	body, err := attest.ParseTDXQuoteBody(q.raw)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := attest.ParseReportData(body.ReportData[:])
	if err != nil {
		t.Fatal(err)
	}
	rtmr3 := body.Measurement.RTMR3
	hash, ok := composeHashOf(q.raw, q.body, attest.Verified{Measurement: body.Measurement}, slog.Default())
	if err := line.checkQuote(q, keys.SignerAddr, hash, ok, rtmr3); err != nil {
		t.Fatal(err)
	}
	facts, err := evidence.BootFactsOf(q.body, rtmr3)
	if err != nil || evidence.KMSRootName(facts.KeyProvider.ID) != "phala" {
		t.Errorf("boot facts = %+v, %v", facts, err)
	}

	bad := q
	bad.body = bytes.Replace(q.body, []byte("resp-bind"), []byte("resp-bond"), 1)
	if line.checkQuote(bad, keys.SignerAddr, hash, ok, rtmr3) == nil {
		t.Error("a changed quote reply is accepted")
	}
	other := &teeLine{Address: address, Endpoint: "https://" + strings.Repeat("a", 40) + origin[48:], verifier: line.verifier}
	if other.checkQuote(q, keys.SignerAddr, hash, ok, rtmr3) == nil {
		t.Error("another app-id is accepted")
	}
	const stranger = "0x00000000000000000000000000000000000000aa"
	if line.checkQuote(q, stranger, hash, ok, rtmr3) == nil {
		t.Error("another signer is accepted for the quote")
	}

	priv, pub, err := crypto.GenerateRecipientKey()
	if err != nil {
		t.Fatal(err)
	}
	req, err := wire.AttachResponseBind(wire.ProfileTool, wire.Request{"tool": json.RawMessage(`"web-search"`), "input": json.RawMessage(`{"query":"q"}`)}, priv)
	if err != nil {
		t.Fatal(err)
	}
	env, err := wire.SealRequestFor(wire.ProfileTool, keys.EncPub, req, nil, keys.SignerAddr, pub)
	if err != nil {
		t.Fatal(err)
	}
	request, _ := json.Marshal(env)
	hr, _ := http.NewRequest("POST", origin+"/v1/tools/run", bytes.NewReader(request))
	hr.Header.Set("Authorization", "Bearer "+os.Getenv("PEERS_TOKEN"))
	resp, err := lines.client.Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	response, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("call = %d %s, %v", resp.StatusCode, response, err)
	}
	var out wire.Response
	if err := json.Unmarshal(response, &out); err != nil {
		t.Fatal(err)
	}
	if err := wire.MatchToolResponse(env, out); err != nil {
		t.Fatal(err)
	}
	key := resp.Header.Get("ZG-Res-Key")
	proof, err := NewSignatureFetcher(&http.Client{Transport: toShell{}}).FetchSignature(ctx, core.Provider{Endpoint: origin}, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := proof.VerifyE2EE(env, out, keys.SignerAddr, sig.Recover); err != nil {
		t.Fatal(err)
	}
	if proof.VerifyE2EE(env, out, stranger, sig.Recover) == nil {
		t.Error("another signer is accepted for the answer")
	}
	plain, err := wire.OpenBoundResponseFor(wire.ProfileTool, priv, out)
	if err != nil || !strings.HasPrefix(string(plain["output"]), `{"results":`) || string(plain["usage"]) != `{"units":1}` {
		t.Errorf("opened = %s, %v", plain, err)
	}
	out["usage"] = json.RawMessage(`{"units":0}`)
	if proof.VerifyE2EE(env, out, keys.SignerAddr, sig.Recover) == nil {
		t.Error("changed units are accepted")
	}

	// For the router's test.
	exchange, _ := json.Marshal(map[string]string{"request": string(request), "response": string(response), "signer": keys.SignerAddr, "key": key})
	if err := os.WriteFile(os.Getenv("PEERS_EXCHANGE"), exchange, 0o600); err != nil {
		t.Fatal(err)
	}
}
