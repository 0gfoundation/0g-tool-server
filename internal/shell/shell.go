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
	// MinToken is the shortest token.
	MinToken = 32
	maxCalls = 20 // at once
)

// Shell is the handler.
type Shell struct {
	id      *tee.Identity
	token   [sha256.Size]byte
	backend *backend
	proofs  *proofs
	calls   chan struct{}
	tools   []byte // the answer to GET /v1/tools
	log     *slog.Logger
	// readGrace is how long a body may take on top of its size.
	readGrace time.Duration
}

// New returns the handler. Callers prove themselves with token; toolServer is
// the base URL of tool-server.
func New(id *tee.Identity, token, toolServer string, log *slog.Logger) (*Shell, error) {
	if len(token) < MinToken {
		return nil, errors.New("TOOL_TOKEN must have at least 32 bytes")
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
		token:     sha256.Sum256([]byte(token)),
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
	defer func() {
		// net/http would log the panic, and its value can hold content.
		if recover() != nil {
			s.log.Error("panic")
			writeError(w, errBackendFailed)
		}
	}()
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

// list answers with the tools, if tool-server is up.
func (s *Shell) list(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		refuse(w)
		return
	}
	if !s.backend.healthy(r.Context()) {
		s.log.Warn("tool-server is not healthy")
		writeError(w, errBackendFailed)
		return
	}
	writeJSON(w, http.StatusOK, s.tools)
}

func (s *Shell) authorized(r *http.Request) bool {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return false
	}
	token, ok := strings.CutPrefix(values[0], "Bearer ")
	got := sha256.Sum256([]byte(token)) // so that the length does not show either
	return ok && subtle.ConstantTimeCompare(got[:], s.token[:]) == 1
}

// refuse answers 401 in the old format, without a code: the router then takes it
// as its own token being refused, and not as an error of its caller.
func refuse(w http.ResponseWriter) {
	writeJSON(w, http.StatusUnauthorized, []byte(`{"error":"unauthorized"}`))
}
