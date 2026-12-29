package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"

	"github.com/0gfoundation/0g-pc-e2ee/client/sig"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/crypto"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/proof"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/wire"
)

func (c *client) do(ctx context.Context, method, url string, body []byte, h http.Header) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	for k, v := range h {
		req.Header[k] = v
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, resp.Header, out, err
}

// session makes the broker's bearer token: a JSON token and the wallet's
// signature over it, as the 0G SDK does.
func session(key string) string { return sessionFor(key, provider) }

// sessionFor is session for another provider's broker.
func sessionFor(key, provider string) string {
	raw, err := hex.DecodeString(key)
	if err != nil {
		panic("bad test key")
	}
	priv := secp256k1.PrivKeyFromBytes(raw)
	address := "0x" + hex.EncodeToString(keccak(priv.PubKey().SerializeUncompressed()[1:])[12:])
	now := time.Now()
	token, _ := json.Marshal(map[string]any{
		"address": address, "provider": provider, "timestamp": now.UnixMilli(),
		"expiresAt": now.Add(time.Hour).UnixMilli(), "nonce": rand.Text(), "generation": 0, "tokenId": 255,
	})
	digest := keccak(append([]byte("\x19Ethereum Signed Message:\n32"), keccak(token)...))
	compact := ecdsa.SignCompact(priv, digest, false) // V, R, S
	signature := append(bytes.Clone(compact[1:]), compact[0])
	return "Bearer app-sk-" + base64.StdEncoding.EncodeToString([]byte(string(token)+"|0x"+hex.EncodeToString(signature)))
}

// sealed is a request on the wire and what is needed to open its response.
type sealed struct {
	tool string
	env  wire.Request
	body []byte
	priv crypto.PrivateKey
}

func (c *client) seal(to crypto.PublicKey, tool, input string) (*sealed, error) {
	name, _ := json.Marshal(tool)
	return c.sealRequest(to, tool, wire.Request{"tool": name, "input": json.RawMessage(input)})
}

// sealRequest seals req as it is, for cases that add fields to it.
func (c *client) sealRequest(to crypto.PublicKey, tool string, req wire.Request) (*sealed, error) {
	priv, pub, err := crypto.GenerateRecipientKey()
	if err != nil {
		return nil, err
	}
	if c.bind {
		if req, err = wire.AttachResponseBind(wire.ProfileTool, req, priv); err != nil {
			return nil, err
		}
	}
	env, err := wire.SealRequestFor(wire.ProfileTool, to, req, nil, c.signer, pub)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(env)
	return &sealed{tool, env, body, priv}, err
}

func (c *client) open(s *sealed, frame wire.Response) (wire.Response, error) {
	if c.bind {
		return wire.OpenBoundResponseFor(wire.ProfileTool, s.priv, frame)
	}
	return wire.OpenResponseFor(wire.ProfileTool, s.priv, frame)
}

// reply is the broker's answer to one sealed request.
type reply struct {
	status int
	header http.Header
	body   []byte
}

func (c *client) post(ctx context.Context, s *sealed, extra http.Header) (*reply, error) {
	h := http.Header{"Content-Type": {"application/json"}, "Authorization": {session(listedKey)}}
	for k, v := range extra {
		h[k] = v
	}
	status, header, body, err := c.do(ctx, "POST", brokerURL+"/v1/proxy/tools/run", s.body, h)
	return &reply{status, header, body}, err
}

// statusError is an answer other than 200.
type statusError int

func (e statusError) Error() string { return fmt.Sprintf("status %d", int(e)) }

func (c *client) signature(ctx context.Context, chatKey string) (proof.ChatSignature, error) {
	var out proof.ChatSignature
	if chatKey == "" {
		return out, errors.New("the response has no ZG-Res-Key")
	}
	status, _, body, err := c.do(ctx, "GET", brokerURL+"/v1/proxy/signature/"+chatKey, nil, nil)
	if err == nil && status != 200 {
		err = statusError(status)
	}
	if err != nil {
		return out, fmt.Errorf("get signature: %w", err)
	}
	return out, json.Unmarshal(body, &out)
}

type output struct {
	SentQuery  string `json:"sent_query"`
	Redactions []struct {
		Type  string `json:"type"`
		Count int    `json:"count"`
	} `json:"redactions"`
	Results []struct {
		Title, URL, Content string
	} `json:"results"`
}

// result is a response whose signature has been verified.
type result struct {
	frame  wire.Response // as received
	opened wire.Response
	sig    proof.ChatSignature
	out    output // of a web search
	units  int
}

// check verifies the signature against the on-chain signer and opens the
// response.
func (c *client) check(ctx context.Context, s *sealed, r *reply) (*result, error) {
	if r.status != 200 {
		return nil, fmt.Errorf("status %d, code %q", r.status, errorCode(r.body))
	}
	res := &result{}
	if err := json.Unmarshal(r.body, &res.frame); err != nil {
		return nil, errors.New("the response is not a JSON object")
	}
	var err error
	// Only the trace may be left out of the AAD, and the broker leaves out exactly that.
	var meta struct {
		Unbound []string `json:"unbound_fields"`
	}
	if json.Unmarshal(res.frame["_e2ee"], &meta) != nil || !slices.Equal(meta.Unbound, []string{"x_0g_trace"}) {
		return nil, fmt.Errorf("_e2ee.unbound_fields is %q, want [x_0g_trace]", meta.Unbound)
	}
	if res.sig, err = c.signature(ctx, r.header.Get("ZG-Res-Key")); err != nil {
		return nil, err
	}
	if err := res.sig.VerifyE2EE(s.env, res.frame, c.signer, sig.Recover); err != nil {
		return nil, fmt.Errorf("signature: %w", err)
	}
	if res.opened, err = c.open(s, res.frame); err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	var usage struct {
		Units *int `json:"units"`
	}
	if s.tool == "web-search" && json.Unmarshal(res.opened["output"], &res.out) != nil || len(res.opened["output"]) == 0 || json.Unmarshal(res.opened["usage"], &usage) != nil || usage.Units == nil {
		return nil, errors.New("the opened response has no output or no units")
	}
	res.units = *usage.Units
	if tool, err := wire.ToolName(res.opened); err != nil || tool != s.tool {
		return nil, fmt.Errorf("the response is from another tool: %q, %v", tool, err)
	}
	if _, ok := res.opened["model"]; ok {
		return nil, errors.New("the response still has a model field")
	}
	// As a gateway does, after opening; and on the frame, as a router does before billing.
	if err := wire.MatchToolResponse(s.env, res.opened); err != nil {
		return nil, err
	}
	if err := wire.MatchToolResponse(s.env, res.frame); err != nil {
		return nil, err
	}
	return res, nil
}

func errorCode(body []byte) string {
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	return e.Error.Code
}

// appendE2EEMember is msg with `"member":value` added at the end of its
// `_e2ee` object as raw bytes, so a member it already has is repeated: what a
// map cannot hold. value must be JSON.
func appendE2EEMember(msg map[string]json.RawMessage, member, value string) (map[string]json.RawMessage, error) {
	if !json.Valid([]byte(value)) {
		return nil, fmt.Errorf("%q is not JSON", value)
	}
	raw := bytes.TrimSpace(msg["_e2ee"])
	if len(raw) < 2 || raw[0] != '{' || raw[len(raw)-1] != '}' {
		return nil, errors.New("_e2ee is not an object")
	}
	name, _ := json.Marshal(member)
	b := append([]byte(nil), bytes.TrimRight(raw[:len(raw)-1], " \t\r\n")...)
	if len(b) > 1 {
		b = append(b, ',')
	}
	b = append(append(append(append(b, name...), ':'), value...), '}')
	out := maps.Clone(msg)
	out["_e2ee"] = b
	return out, nil
}
