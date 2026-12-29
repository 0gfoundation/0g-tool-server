// Package tee gives tool-shell its keys and the proof that they belong to this
// CVM. It follows 0g-serving-broker's api/common/tee, for dstack only.
package tee

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"

	"github.com/0gfoundation/0g-pc-e2ee/protocol/attest"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/crypto"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/wire"
	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/sha3"
)

// maxReply bounds what is read from dstack. A quote reply takes some 100 KB.
const maxReply = 8 << 20

// Identity is the keys of this process and the quote over them. It does not
// change once made.
type Identity struct {
	signer *secp256k1.PrivateKey
	// Address is the signer's, 0x and lower case.
	Address string
	// EncKey opens the requests. It is new at each start and never leaves.
	EncKey crypto.PrivateKey
	// KeyID names EncKey's public half in a request (SPEC §4.3).
	KeyID []byte
	// Quote is the body of GET /v1/quote, QuoteSignature its signature.
	Quote          []byte
	QuoteSignature string
}

// New asks the dstack guest agent at socket for the signing key and a quote. It
// fails unless the quote has all that the gateway needs: a CVM without it could
// never be verified.
func New(ctx context.Context, socket string) (*Identity, error) {
	agent := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
	}}

	var key struct {
		Key string `json:"key"`
	}
	if err := call(ctx, agent, "GetKey", map[string]string{"path": "/", "purpose": ""}, &key); err != nil {
		return nil, err
	}
	signer, err := parseKey(key.Key)
	if err != nil {
		return nil, err
	}
	encKey, encPub, err := crypto.GenerateRecipientKey()
	if err != nil {
		return nil, errors.New("cannot make the encryption key")
	}
	addr := keccak(signer.PubKey().SerializeUncompressed()[1:])[12:]
	keyID := sha256.Sum256(encPub)
	id := &Identity{signer: signer, Address: "0x" + hex.EncodeToString(addr), EncKey: encKey, KeyID: keyID[:8]}

	id.Quote, err = quote(ctx, agent, reportData(encPub, addr))
	if err != nil {
		return nil, err
	}
	id.QuoteSignature = id.Sign(string(keccak(id.Quote)))
	return id, nil
}

// Sign returns the personal_sign (EIP-191) signature of text.
func (id *Identity) Sign(text string) string {
	hash := keccak(fmt.Appendf(nil, "\x19Ethereum Signed Message:\n%d%s", len(text), text))
	sig := ecdsa.SignCompact(id.signer, hash, false) // v, 27 or 28, then r and s
	return "0x" + hex.EncodeToString(append(sig[1:], sig[0]))
}

// reportData is what the quote covers (SPEC §4.2): the encryption key, the
// signer's address, the version of this layout and 8 zeros.
func reportData(encPub crypto.PublicKey, addr []byte) []byte {
	data := make([]byte, 64)
	copy(data, encPub)
	copy(data[32:], addr)
	binary.BigEndian.PutUint32(data[52:], attest.ReportDataVersion)
	return data
}

// quote returns the body of GET /v1/quote.
func quote(ctx context.Context, agent *http.Client, reportData []byte) ([]byte, error) {
	var q struct {
		Quote    string `json:"quote"`
		EventLog string `json:"event_log"`
		VMConfig string `json:"vm_config"`
	}
	if err := call(ctx, agent, "GetQuote", map[string]string{"report_data": hex.EncodeToString(reportData)}, &q); err != nil {
		return nil, err
	}
	var info struct {
		TCBInfo json.RawMessage `json:"tcb_info"` // an object, or a string with one
	}
	if err := call(ctx, agent, "Info", struct{}{}, &info); err != nil {
		return nil, err
	}
	if q.EventLog == "" || q.VMConfig == "" {
		return nil, errors.New("dstack's quote has no event_log or no vm_config")
	}
	body, err := json.Marshal(map[string]any{
		"quote":         q.Quote,
		"event_log":     q.EventLog,
		"vm_config":     q.VMConfig,
		"report_data":   reportData,
		"tcb_info":      info.TCBInfo,
		"e2ee_features": []string{wire.FeatureResponseBind},
	})
	if err != nil {
		return nil, errors.New("cannot encode the quote")
	}

	// Read it as the gateway does.
	raw, err := attest.DecodeQuoteResponse(body)
	if err != nil {
		return nil, errors.New("dstack's quote is not hex")
	}
	parsed, err := attest.ParseTDXQuoteBody(raw)
	if err != nil || !bytes.Equal(parsed.ReportData[:], reportData) {
		return nil, errors.New("dstack's quote does not cover our keys")
	}
	if _, err := attest.AppComposeFromQuoteResponse(body); err != nil {
		return nil, errors.New("dstack gives no tcb_info with an app_compose: is public_tcbinfo on?")
	}
	return body, nil
}

// call makes one call to the guest agent. Its errors quote nothing it sent,
// which can be a key.
func call(ctx context.Context, agent *http.Client, method string, in, out any) error {
	payload, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("dstack %s: cannot encode the request", method)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://dstack/"+method, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("dstack %s: cannot create the request", method)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := agent.Do(req)
	if err != nil {
		return fmt.Errorf("dstack %s: no answer", method)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("dstack %s: status %d", method, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil || len(body) > maxReply || json.Unmarshal(body, out) != nil {
		return fmt.Errorf("dstack %s: unusable answer", method)
	}
	return nil
}

func parseKey(s string) (*secp256k1.PrivateKey, error) {
	b, err := hex.DecodeString(s)
	var k secp256k1.ModNScalar
	if err != nil || len(b) != 32 || k.SetByteSlice(b) || k.IsZero() {
		return nil, errors.New("dstack's key is not a secp256k1 key in hex")
	}
	return secp256k1.NewPrivateKey(&k), nil
}

func keccak(b []byte) []byte {
	h := sha3.NewLegacyKeccak256()
	h.Write(b)
	return h.Sum(nil)
}
