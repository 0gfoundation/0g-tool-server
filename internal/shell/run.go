package shell

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/0gfoundation/0g-pc-e2ee/protocol/proof"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/wire"
)

const (
	maxRequest = 64 << 10
	readRate   = 1 << 20 // bytes a second
	// maxSealed is the longest answer. The gateway reads 1 MiB, with the trace
	// that the router adds, and would refuse a longer one after the charge.
	maxSealed = 1<<20 - 16<<10
)

// run handles POST /v1/tools/run.
func (s *Shell) run(w http.ResponseWriter, r *http.Request) {
	// Also bounds what net/http reads of a body that is refused unread.
	conn := http.NewResponseController(w)
	length := r.ContentLength
	if length < 0 || length > maxRequest {
		length = maxRequest
	}
	conn.SetReadDeadline(time.Now().Add(s.readGrace + time.Duration(length)*time.Second/readRate))

	env := s.caller(r)
	if env == "" {
		refuse(w) // not logged: anyone could fill the log
		return
	}
	log := s.log.With("env", env)
	defer recovered(w, log)
	select {
	case s.calls <- struct{}{}:
		defer func() { <-s.calls }()
	default:
		log.Warn("call refused", "status", errBusy.status, "code", errBusy.code, "reason", "too many calls")
		writeError(w, errBusy)
		return
	}
	// Before the tool runs: a result whose signature has no place is paid for
	// and lost.
	place := s.proofs.reserve()
	if place == nil {
		log.Warn("call refused", "status", errBusy.status, "code", errBusy.code, "reason", "too many signatures")
		writeError(w, errBusy)
		return
	}
	defer place.release()

	start := time.Now()
	body, e, reason := readBody(r)
	if e == nil {
		// The connection is still read, to notice that the caller is gone.
		conn.SetReadDeadline(time.Time{})
	}
	var c *call
	if e == nil {
		c, e, reason = s.open(body)
	}
	var res *result
	if e == nil {
		res, e, reason = s.backend.run(r.Context(), c.tool, c.input)
	}
	var sealed, signature []byte
	if e == nil {
		sealed, signature, e, reason = s.seal(c, res)
	}
	// net/http ends the context after a body that is too slow, too, but that
	// caller is still there.
	if r.Context().Err() != nil && e != errRequestTimeout {
		log.Warn("tool call", "reason", "caller disconnected", "duration_ms", time.Since(start).Milliseconds())
		if e == nil {
			e = errBackendFailed
		}
		writeError(w, e) // nobody reads it
		return
	}
	attrs := []any{slog.Int64("duration_ms", time.Since(start).Milliseconds())}
	if c != nil {
		attrs = append(attrs, slog.String("tool", c.tool)) // one that is offered
	}
	if e != nil {
		log.Warn("tool call", append(attrs, "status", e.status, "code", e.code, "reason", reason)...)
		writeError(w, e)
		return
	}
	log.Info("tool call", append(attrs, "status", http.StatusOK, "units", res.units)...)

	// The signature first: the router asks for it as soon as it has the answer.
	w.Header().Set("ZG-Res-Key", place.publish(signature))
	writeJSON(w, http.StatusOK, sealed)
}

func readBody(r *http.Request) ([]byte, *apiError, string) {
	if r.ContentLength > maxRequest {
		return nil, errInvalidInput, "request too large"
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequest+1))
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		return nil, errRequestTimeout, "request too slow"
	case err != nil:
		return nil, errInvalidInput, "request broken off"
	case len(body) > maxRequest:
		return nil, errInvalidInput, "request too large"
	}
	return body, nil, ""
}

// call is an opened request.
type call struct {
	envelope wire.Request
	tool     string
	input    json.RawMessage
	bind     []byte // what the answer is bound to
	replyTo  []byte // the public key it is sealed to
}

// open checks a sealed request and opens it.
func (s *Shell) open(body []byte) (*call, *apiError, string) {
	if err := wire.CheckToolMembers(body); errors.Is(err, wire.ErrNotJSONObject) {
		return nil, errEncryptionRequired, "not a JSON object"
	} else if err != nil {
		return nil, errInvalidInput, "too many members"
	}
	var env wire.Request
	if json.Unmarshal(body, &env) != nil {
		return nil, errEncryptionRequired, "not a JSON object"
	}
	if _, sealed := env["_e2ee"]; !sealed {
		return nil, errEncryptionRequired, "not encrypted"
	}
	tool, err := wire.ToolName(env)
	if err != nil {
		return nil, errInvalidInput, "no tool name"
	}
	if _, old := env["model"]; old { // named the tool before
		return nil, errInvalidInput, "has model"
	}
	if wire.CheckToolRequest(env) != nil {
		return nil, errEncryptionRequired, "bad envelope"
	}
	if _, offered := maxUnits[tool]; !offered {
		return nil, errUnknownTool, "unknown tool"
	}
	meta, err := env.E2EE()
	if err != nil {
		return nil, errEncryptionRequired, "bad envelope"
	}
	keyID, err := base64.RawURLEncoding.DecodeString(meta.KeyID)
	if err != nil {
		return nil, errEncryptionRequired, "bad envelope"
	}
	if !bytes.Equal(keyID, s.id.KeyID) {
		return nil, errKeyMismatch, "old encryption key"
	}
	if !strings.EqualFold(meta.SignerAddr, s.id.Address) {
		return nil, errEncryptionRequired, "for another signer"
	}
	opened, err := wire.OpenRequestFor(wire.ProfileTool, s.id.EncKey, env)
	if err != nil {
		return nil, errEncryptionRequired, "cannot be opened"
	}
	bind, opened, err := wire.TakeResponseBind(wire.ProfileTool, opened)
	if err != nil || bind == nil {
		return nil, errEncryptionRequired, "no response binding"
	}
	replyTo, err := base64.RawURLEncoding.DecodeString(meta.ClientEphPub)
	if err != nil {
		return nil, errEncryptionRequired, "bad envelope"
	}
	return &call{envelope: env, tool: tool, input: opened["input"], bind: bind, replyTo: replyTo}, nil, ""
}

// seal returns the sealed answer and the body of its signature.
func (s *Shell) seal(c *call, res *result) (sealed, signature []byte, e *apiError, reason string) {
	tool, err1 := json.Marshal(c.tool)
	usage, err2 := json.Marshal(map[string]int64{"units": res.units})
	if err1 != nil || err2 != nil {
		return nil, nil, errBackendFailed, "cannot encode the result"
	}
	answer, err := wire.SealBoundResponseFor(wire.ProfileTool, c.replyTo, c.bind,
		wire.Response{"tool": tool, "output": res.output, "usage": usage}, []string{"output"}, "x_0g_trace")
	if err != nil {
		return nil, nil, errBackendFailed, "cannot seal the result"
	}
	if sealed, err = json.Marshal(answer); err != nil {
		return nil, nil, errBackendFailed, "cannot encode the result"
	}
	if len(sealed) > maxSealed {
		return nil, nil, errBackendFailed, "result too large"
	}
	text, err := proof.SignedTextE2EE(c.envelope, answer)
	if err != nil {
		return nil, nil, errBackendFailed, "cannot sign the result"
	}
	signature, err = json.Marshal(map[string]string{
		"text": text, "signature": s.id.Sign(text), "signing_address": s.id.Address, "signing_algo": "ecdsa",
	})
	if err != nil {
		return nil, nil, errBackendFailed, "cannot sign the result"
	}
	return sealed, signature, nil, ""
}
