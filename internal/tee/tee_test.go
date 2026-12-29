package tee

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-pc-e2ee/protocol/attest"
	"github.com/0gfoundation/0g-tool-server/internal/tee/teetest"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// recover returns the address that signed text, as the gateway finds it.
func recoverSigner(t *testing.T, text, signature string) string {
	t.Helper()
	b, err := hex.DecodeString(strings.TrimPrefix(signature, "0x"))
	if err != nil || len(b) != 65 || !strings.HasPrefix(signature, "0x") || b[64] < 27 || b[64] > 28 {
		t.Fatalf("signature = %s", signature)
	}
	prefix := "\x19Ethereum Signed Message:\n"
	hash := keccak([]byte(prefix + itoa(len(text)) + text))
	pub, _, err := ecdsa.RecoverCompact(append([]byte{b[64]}, b[:64]...), hash)
	if err != nil {
		t.Fatal(err)
	}
	return "0x" + hex.EncodeToString(keccak(pub.SerializeUncompressed()[1:])[12:])
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestIdentity(t *testing.T) {
	socket := teetest.Serve(t, teetest.Good())
	id, err := New(context.Background(), socket)
	if err != nil {
		t.Fatal(err)
	}
	// The address of the key 0x11…11, from a wallet.
	if id.Address != "0x19e7e376e7c213b7e7e7e46cc70a5dd086daff2a" {
		t.Errorf("address = %s", id.Address)
	}
	if got := recoverSigner(t, "hello", id.Sign("hello")); got != id.Address {
		t.Errorf("signed by %s", got)
	}
	if got := recoverSigner(t, string(keccak(id.Quote)), id.QuoteSignature); got != id.Address {
		t.Errorf("quote signed by %s", got)
	}

	raw, err := attest.DecodeQuoteResponse(id.Quote)
	if err != nil {
		t.Fatal(err)
	}
	body, err := attest.ParseTDXQuoteBody(raw)
	if err != nil {
		t.Fatal(err)
	}
	data, err := attest.ParseReportData(body.ReportData[:]) // checks version and zeros
	if err != nil || data.SignerAddr != id.Address {
		t.Errorf("report data = %+v, %v", data, err)
	}
	if compose, err := attest.AppComposeFromQuoteResponse(id.Quote); err != nil || string(compose) != teetest.AppCompose {
		t.Errorf("app_compose = %s, %v", compose, err)
	}
	var reply struct {
		EventLog string   `json:"event_log"`
		VMConfig string   `json:"vm_config"`
		Features []string `json:"e2ee_features"`
	}
	if json.Unmarshal(id.Quote, &reply) != nil || reply.EventLog == "" || reply.VMConfig == "" || len(reply.Features) != 1 || reply.Features[0] != "resp-bind" {
		t.Errorf("quote = %s", id.Quote)
	}

	// After a restart the signer is the same and the encryption key is not.
	again, err := New(context.Background(), socket)
	if err != nil {
		t.Fatal(err)
	}
	if again.Address != id.Address || bytes.Equal(again.KeyID, id.KeyID) || bytes.Equal(again.EncKey, id.EncKey) {
		t.Error("want the same signer and another encryption key")
	}
}

func TestTCBInfoAsObject(t *testing.T) {
	replies := teetest.Good()
	replies["Info"] = func(map[string]string) any {
		return map[string]any{"tcb_info": map[string]string{"app_compose": teetest.AppCompose}}
	}
	if _, err := New(context.Background(), teetest.Serve(t, replies)); err != nil {
		t.Error(err)
	}
}

// TestUnusable checks that there is no identity that could never be verified.
func TestUnusable(t *testing.T) {
	key := func(k string) func(map[string]string) any {
		return func(map[string]string) any { return map[string]string{"key": k} }
	}
	info := func(v any) func(map[string]string) any {
		return func(map[string]string) any { return map[string]any{"tcb_info": v} }
	}
	without := func(name string) func(map[string]string) any {
		return func(r map[string]string) any {
			q := teetest.Good()["GetQuote"](r).(map[string]string)
			delete(q, name)
			return q
		}
	}
	for name, c := range map[string]struct {
		method string
		reply  func(map[string]string) any
	}{
		"GetKey fails":             {"GetKey", nil},
		"key not hex":              {"GetKey", key("secret-of-dstack")},
		"key too short":            {"GetKey", key("11")},
		"key is zero":              {"GetKey", key(strings.Repeat("0", 64))},
		"key too large":            {"GetKey", key(strings.Repeat("f", 64))},
		"GetQuote fails":           {"GetQuote", nil},
		"no quote":                 {"GetQuote", without("quote")},
		"no event_log":             {"GetQuote", without("event_log")},
		"no vm_config":             {"GetQuote", without("vm_config")},
		"quote of others":          {"GetQuote", func(map[string]string) any { return teetest.Good()["GetQuote"](map[string]string{"report_data": "00"}) }},
		"Info fails":               {"Info", nil},
		"no tcb_info":              {"Info", func(map[string]string) any { return map[string]string{} }},
		"tcb_info empty":           {"Info", info("")},
		"no app_compose":           {"Info", info("{}")},
		"app_compose empty":        {"Info", info(`{"app_compose":""}`)},
		"app_compose is an object": {"Info", info(map[string]any{"app_compose": map[string]string{}})},
	} {
		replies := teetest.Good()
		replies[c.method] = c.reply
		_, err := New(context.Background(), teetest.Serve(t, replies))
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "secret-of-dstack") {
			t.Errorf("%s: the error quotes dstack: %v", name, err)
		}
	}
	if _, err := New(context.Background(), "/nonexistent"); err == nil {
		t.Error("no agent: accepted")
	}
}
