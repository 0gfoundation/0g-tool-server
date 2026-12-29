package shell

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

const (
	proofTTL  = 10 * time.Minute
	maxProofs = 10000
)

// proofs keeps the signatures of answered calls until the router and the
// gateway have fetched them. When it is full it takes no new call, rather than
// drop the signature of one that is already paid for.
type proofs struct {
	mu        sync.Mutex
	byKey     map[string]signature
	reserved  int
	nextSweep time.Time
	now       func() time.Time
}

type signature struct {
	body    []byte
	expires time.Time
}

func newProofs() *proofs { return &proofs{byKey: map[string]signature{}, now: time.Now} }

// reservation is the place of a call that has no signature yet.
type reservation struct {
	p    *proofs
	done bool
}

// reserve takes a place, or returns nil when there is none.
func (p *proofs) reserve() *reservation {
	p.mu.Lock()
	defer p.mu.Unlock()
	if now := p.now(); !now.Before(p.nextSweep) {
		for key, sig := range p.byKey {
			if !now.Before(sig.expires) {
				delete(p.byKey, key)
			}
		}
		p.nextSweep = now.Add(time.Second)
	}
	if len(p.byKey)+p.reserved >= maxProofs {
		return nil
	}
	p.reserved++
	return &reservation{p: p}
}

// release gives the place back unless publish has used it.
func (r *reservation) release() {
	r.p.mu.Lock()
	defer r.p.mu.Unlock()
	if !r.done {
		r.done = true
		r.p.reserved--
	}
}

// publish keeps body in the place and returns its key.
func (r *reservation) publish(body []byte) string {
	var b [16]byte
	rand.Read(b[:]) // never fails
	key := base64.RawURLEncoding.EncodeToString(b[:])
	r.p.mu.Lock()
	defer r.p.mu.Unlock()
	r.done = true
	r.p.reserved--
	r.p.byKey[key] = signature{body, r.p.now().Add(proofTTL)}
	return key
}

func (p *proofs) get(key string) ([]byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	sig, ok := p.byKey[key]
	if !ok || !p.now().Before(sig.expires) {
		return nil, false
	}
	return sig.body, true
}
