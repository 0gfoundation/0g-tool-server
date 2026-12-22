package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/sha3"

	"github.com/0gfoundation/0g-pc-e2ee/client/dcap"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/attest"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/crypto"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/wire"
)

// client is a caller that has checked who the broker is.
type client struct {
	http   *http.Client
	encPub crypto.PublicKey // from the quote, not from /v1/e2ee/pubkey
	signer string           // the TEE signer registered on chain
	bind   bool             // the broker can bind responses to requests (SPEC §7.6)
}

// connect takes the encryption key from the broker's quote and checks that the
// quote, the public key endpoint and the chain agree on the identity.
func connect(ctx context.Context, verbose bool) (*client, error) {
	c := &client{http: &http.Client{Timeout: 60 * time.Second}}

	status, _, reply, err := c.do(ctx, "GET", brokerURL+"/v1/quote?legacy=false", nil, nil)
	if err != nil || status != 200 {
		return nil, fmt.Errorf("get quote: status %d, %v", status, err)
	}
	var id attest.ReportData
	switch mode := os.Getenv("TEE"); mode {
	case "tdx":
		if verbose {
			if err := os.WriteFile(filepath.Join(reportsDir, "quote.json"), reply, 0o644); err != nil {
				return nil, err
			}
		}
		if id, err = verifyTDX(reply, verbose); err != nil {
			return nil, err
		}
		if verbose {
			fmt.Println("TEE: real TDX quote, verified")
		}
	case "mock":
		var q struct {
			ReportData string `json:"report_data"`
			IntelQuote string `json:"intel_quote"`
		}
		if json.Unmarshal(reply, &q) != nil || q.IntelQuote != "mock_intel_quote" {
			return nil, errors.New("TEE=mock, but the broker does not run the mock TEE")
		}
		raw, err := base64.StdEncoding.DecodeString(q.ReportData)
		if err != nil {
			return nil, err
		}
		if id, err = attest.ParseReportData(raw); err != nil {
			return nil, err
		}
		if verbose {
			fmt.Println("TEE: MOCK, which proves nothing about the broker")
		}
	default:
		return nil, fmt.Errorf("TEE=%q, want tdx or mock", mode)
	}

	var pubkey struct {
		EncPub string `json:"enc_pub"`
		Signer string `json:"signer_address"`
	}
	status, _, body, err := c.do(ctx, "GET", brokerURL+"/v1/e2ee/pubkey", nil, nil)
	if err != nil || status != 200 || json.Unmarshal(body, &pubkey) != nil {
		return nil, fmt.Errorf("get public key: status %d, %v", status, err)
	}
	published, err := decodeKey(pubkey.EncPub)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(published, id.EncPub) {
		return nil, errors.New("the published encryption key is not the one in the quote")
	}

	onChain, err := c.chainSigner(ctx)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(onChain, id.SignerAddr) || !strings.EqualFold(onChain, pubkey.Signer) {
		return nil, errors.New("the chain, the quote and the public key endpoint name different signers")
	}

	var features struct {
		E2EE []string `json:"e2ee_features"`
	}
	_ = json.Unmarshal(reply, &features)
	c.encPub, c.signer = id.EncPub, onChain
	// The broker always offers it, and the tool interface relies on it.
	if !slices.Contains(features.E2EE, wire.FeatureResponseBind) {
		return nil, errors.New("the quote does not offer response binding (resp-bind)")
	}
	c.bind = true
	if verbose {
		fmt.Printf("encryption key in the quote = published key: %x\n", []byte(c.encPub))
		fmt.Printf("signer in the quote = on chain = published: %s\n", c.signer)
		fmt.Printf("response binding offered: %t\n", c.bind)
	}
	return c, nil
}

func decodeKey(s string) ([]byte, error) {
	if b, err := hex.DecodeString(strings.TrimPrefix(s, "0x")); err == nil && len(b) == 32 {
		return b, nil
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawURLEncoding, base64.RawStdEncoding, base64.URLEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	return nil, errors.New("enc_pub is not a 32-byte key in hex or base64")
}

// verifyTDX checks the quote's signature up to Intel's root, the platform's TCB
// and revocation, and that the TD is not a debug one, whose memory the host can
// read. It does not judge WHICH software runs: this machine's measured compose
// file is the placeholder, not our containers.
func verifyTDX(reply []byte, verbose bool) (attest.ReportData, error) {
	raw, err := attest.DecodeQuoteResponse(reply)
	if err != nil {
		return attest.ReportData{}, err
	}
	// The offsets below and in attest.ParseTDXQuoteBody are those of version 4.
	if len(raw) < 2 || raw[0] != 4 || raw[1] != 0 {
		return attest.ReportData{}, errors.New("not a version 4 TDX quote")
	}
	// Intel's own service by default; PCCS_URL names a mirror.
	_, rd, err := dcap.NewQuoteParser(dcap.Config{PCCSBaseURL: os.Getenv("PCCS_URL")})(raw)
	if err != nil {
		return attest.ReportData{}, err
	}
	const tdAttributes = 48 + 120 // header, then the offset in the TD report body
	if raw[tdAttributes]&1 != 0 {
		return attest.ReportData{}, errors.New("the TD runs in debug mode")
	}
	id, err := attest.ParseReportData(rd[:])
	if err == nil && verbose {
		body, _ := attest.ParseTDXQuoteBody(raw)
		fmt.Println("TDX quote: signature chain, TCB, revocation and debug bit all pass")
		fmt.Printf("  MRTD  %x\n  RTMR3 %x\n  mr_config_id %x\n", body.Measurement.MRTD, body.Measurement.RTMR3, body.MRConfigID)
		fmt.Printf("  report_data: enc_pub %x, signer %s\n", []byte(id.EncPub), id.SignerAddr)
	}
	return id, err
}

func keccak(b []byte) []byte {
	h := sha3.NewLegacyKeccak256()
	h.Write(b)
	return h.Sum(nil)
}

// chainSigner reads teeSignerAddress from getService(provider).
func (c *client) chainSigner(ctx context.Context) (string, error) {
	call := hex.EncodeToString(keccak([]byte("getService(address)"))[:4]) + strings.Repeat("0", 24) + strings.TrimPrefix(provider, "0x")
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"eth_call","params":[{"to":%q,"data":"0x%s"},"latest"]}`, contract, call)
	status, _, reply, err := c.do(ctx, "POST", rpcURL, []byte(body), http.Header{"Content-Type": {"application/json"}})
	var out struct {
		Result string `json:"result"`
	}
	if err != nil || status != 200 || json.Unmarshal(reply, &out) != nil {
		return "", fmt.Errorf("read the service from the chain: status %d, %v", status, err)
	}
	data, err := hex.DecodeString(strings.TrimPrefix(out.Result, "0x"))
	// One word of offset, then the struct; teeSignerAddress is its tenth field.
	const start = 32 + 9*32
	if err != nil || len(data) < start+32 {
		return "", errors.New("the provider is not registered on the chain")
	}
	return "0x" + hex.EncodeToString(data[start+12:start+32]), nil
}
