package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
)

// Keys made up for each run, in the forms of wallets and of HTTP: the tool
// server must take them out of a search before it reaches Exa (mockexa).

const alphabet58 = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

func encode58(b []byte) string {
	n, radix, digit := new(big.Int).SetBytes(b), big.NewInt(58), new(big.Int)
	var out []byte
	for n.Sign() > 0 {
		n.DivMod(n, radix, digit)
		out = append(out, alphabet58[digit.Int64()])
	}
	for _, c := range b {
		if c != 0 {
			break
		}
		out = append(out, '1')
	}
	slices.Reverse(out)
	return string(out)
}

func check58(b []byte) string {
	sum := sha256.Sum256(b)
	sum = sha256.Sum256(sum[:])
	return encode58(append(slices.Clone(b), sum[:4]...))
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// walletKey is one made-up secret, the parts of it that must not reach Exa,
// and the one redaction the tool server must report for it.
type walletKey struct {
	name, text, kind string
	parts            []string
}

// chunks cuts s into pieces of n (the last one may be shorter), so a key with
// only its ends taken out still leaves a piece to find.
func chunks(s string, n int) []string {
	var out []string
	for len(s) > n {
		out = append(out, s[:n])
		s = s[n:]
	}
	return append(out, s)
}

func walletKeys() []walletKey {
	var keys []walletKey
	wif := check58(append(append([]byte{0x80}, randomBytes(32)...), 0x01))
	keys = append(keys, walletKey{"a WIF key", wif, "secret", chunks(wif, 12)})

	xprv := []byte{0x04, 0x88, 0xAD, 0xE4, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	xprv = append(append(append(xprv, randomBytes(32)...), 0), randomBytes(32)...)
	x := check58(xprv)
	keys = append(keys, walletKey{"an xprv key", x, "secret", chunks(x, 12)})

	_, pair, _ := ed25519.GenerateKey(rand.Reader)
	sol := encode58(pair)
	keys = append(keys, walletKey{"a Solana key (base58)", sol, "secret", chunks(sol, 12)})
	var nums, lists []string
	for _, c := range pair {
		nums = append(nums, fmt.Sprint(c))
	}
	for i := 0; i < len(nums); i += 8 {
		lists = append(lists, strings.Join(nums[i:i+8], ","))
	}
	keys = append(keys, walletKey{"a Solana key (byte list)", "[" + strings.Join(nums, ",") + "]", "secret", lists})

	h := hex.EncodeToString(randomBytes(32))
	groups := chunks(h, 8)
	keys = append(keys, walletKey{"64 hex digits in two halves", h[:32] + " " + h[32:], "hex_secret", groups})
	keys = append(keys, walletKey{"64 hex digits in groups of 8", strings.Join(groups, "-"), "hex_secret", groups})
	keys = append(keys, walletKey{"64 hex digits over a spelled-out line break", h[:32] + `\n` + h[32:], "hex_secret", groups})

	login := base64.StdEncoding.EncodeToString([]byte("devuser:" + hex.EncodeToString(randomBytes(8))))
	keys = append(keys, walletKey{"Authorization: Basic", "Authorization: Basic " + login, "secret", chunks(strings.TrimRight(login, "="), 8)})
	return keys
}

func (t *suite) walletSecrets() {
	for _, k := range walletKeys() {
		t.test("redacted before Exa: "+k.name, func() error {
			query := t.kept + " weather " + k.text + " import"
			_, _, res, err := t.search(toolBody(query), nil)
			if err != nil {
				return err
			}
			// No part of a key carries the marker: record one, so the scan
			// also finds a key that only a log line or a row kept.
			if err := record("markers", k.parts[len(k.parts)/2]); err != nil {
				return err
			}
			if len(res.out.Redactions) != 1 || string(res.out.Redactions[0].Type) != k.kind || res.out.Redactions[0].Count != 1 {
				return fmt.Errorf("redactions reported: %v, want one %s", res.out.Redactions, k.kind)
			}
			got, err := t.c.recorded(t.ctx)
			if err != nil || len(got) != 1 {
				return fmt.Errorf("mockexa got %d searches, %v", len(got), err)
			}
			var body struct {
				Query string `json:"query"`
			}
			if json.Unmarshal([]byte(got[0].Body), &body) != nil || !strings.Contains(body.Query, t.kept) {
				return errors.New("mockexa got no query with the marker")
			}
			for i, p := range k.parts {
				if strings.Contains(got[0].Body, p) {
					return fmt.Errorf("part %d of the key reached mockexa", i)
				}
			}
			return nil
		})
	}
}
