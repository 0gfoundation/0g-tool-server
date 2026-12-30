// Package shell is the HTTP interface of tool-shell, the only way into the CVM
// of the tools. It opens sealed calls, has tool-server run them, and seals and
// signs the results.
//
// The router and the operator see its errors and logs, so neither may hold
// anything that a caller, tool-server or a web page wrote.
package shell

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/0gfoundation/0g-tool-server/internal/tee"
)

// maxUnits lists the tools that are offered, with the most units of a call.
var maxUnits = map[string]int64{"web-search": 1}

const (
	minToken = 32 // bytes
	maxCalls = 20 // at once
)

// Tokens are what the routers prove themselves with, one for each environment.
// Both allow the same.
type Tokens struct{ Staging, Mainnet string }

// Check names the variable of a bad token, never its value.
func (t Tokens) Check() error {
	switch {
	case len(t.Staging) < minToken:
		return errors.New("TOOL_TOKEN_STAGING must have at least 32 bytes")
	case len(t.Mainnet) < minToken:
		return errors.New("TOOL_TOKEN_MAINNET must have at least 32 bytes")
	case t.Staging == t.Mainnet:
		return errors.New("TOOL_TOKEN_STAGING and TOOL_TOKEN_MAINNET must differ")
	}
	return nil
}

// Shell is the handler.
type Shell struct {
	id      *tee.Identity
	staging [sha256.Size]byte // the hash of the token
	mainnet [sha256.Size]byte
	backend *backend
	proofs  *proofs
	calls   chan struct{}
	tools   []byte // the answer to GET /v1/tools
	log     *slog.Logger
	// readGrace is how long a body may take on top of its size.
	readGrace time.Duration
}

// New returns the handler. toolServer is the base URL of tool-server.
func New(id *tee.Identity, tokens Tokens, toolServer string, log *slog.Logger) (*Shell, error) {
	if err := tokens.Check(); err != nil {
		return nil, err
	}
	type entry struct {
		Tool string `json:"tool"`
	}
	list := struct {
		Tools []entry `json:"tools"`
	}{}
	for name := range maxUnits {
		list.Tools = append(list.Tools, entry{name})
	}
	tools, err := json.Marshal(list)
	if err != nil {
		return nil, err
	}
	return &Shell{
		id:        id,
		staging:   sha256.Sum256([]byte(tokens.Staging)),
		mainnet:   sha256.Sum256([]byte(tokens.Mainnet)),
		backend:   newBackend(toolServer),
		proofs:    newProofs(),
		calls:     make(chan struct{}, maxCalls),
		tools:     tools,
		log:       log,
		readGrace: 5 * time.Second,
	}, nil
}

// ServeHTTP picks the endpoint. http.ServeMux is not used: it answers some
// requests with a redirect or a 405, and the gateway gives up on a signature,
// already paid for, on any 4xx but 404.
func (s *Shell) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer recovered(w, s.log)
	switch route := r.Method + " " + r.URL.Path; route {
	case "POST /v1/tools/run":
		s.run(w, r)
	case "GET /v1/tools":
		s.list(w, r)
	case "GET /v1/quote":
		w.Header().Set("ZG-Quote-Signature", s.id.QuoteSignature)
		writeJSON(w, http.StatusOK, s.id.Quote)
	default:
		key, ok := strings.CutPrefix(route, "GET /v1/signature/")
		if !ok {
			key, ok = strings.CutPrefix(route, "GET /v1/proxy/signature/")
		}
		if ok {
			if proof, found := s.proofs.get(key); found {
				writeJSON(w, http.StatusOK, proof)
				return
			}
		}
		writeError(w, errNotFound)
	}
}

// recovered is deferred. net/http would log a panic, and its value can hold
// content.
func recovered(w http.ResponseWriter, log *slog.Logger) {
	if recover() != nil {
		log.Error("panic")
		writeError(w, errBackendFailed)
	}
}

// list answers with the tools, if tool-server is up.
func (s *Shell) list(w http.ResponseWriter, r *http.Request) {
	env := s.caller(r)
	if env == "" {
		refuse(w)
		return
	}
	if !s.backend.healthy(r.Context()) {
		s.log.Warn("tool-server is not healthy", "env", env)
		writeError(w, errBackendFailed)
		return
	}
	writeJSON(w, http.StatusOK, s.tools)
}

// caller returns the environment whose token the request has, or "".
func (s *Shell) caller(r *http.Request) string {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return ""
	}
	token, ok := strings.CutPrefix(values[0], "Bearer ")
	got := sha256.Sum256([]byte(token)) // so that the length does not show either
	// Always both, so that the time does not show which one it is.
	staging := subtle.ConstantTimeCompare(got[:], s.staging[:])
	mainnet := subtle.ConstantTimeCompare(got[:], s.mainnet[:])
	switch {
	case !ok:
		return ""
	case staging == 1:
		return "staging"
	case mainnet == 1:
		return "mainnet"
	}
	return ""
}

// refuse answers 401 in the old format, without a code: the router then takes it
// as its own token being refused, and not as an error of its caller.
func refuse(w http.ResponseWriter) {
	writeJSON(w, http.StatusUnauthorized, []byte(`{"error":"unauthorized"}`))
}
