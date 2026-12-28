package redact

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

// Private keys of wallets, in the forms in which wallets export them. Public
// addresses and transaction signatures use the same alphabet and must stay, so
// except for the prefix of an extended key, a candidate has to prove itself: by
// its checksum, or by holding the public key that belongs to it.

const base58 = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

var walletPatterns = []secretPattern{
	// An extended private key (BIP 32). Also one that is cut off, or broken in
	// two: then the parts have the right length together, which keeps apart the
	// key or address that may come next.
	{regexp.MustCompile(`[xyztuvYZUV]prv[1-9A-HJ-NP-Za-km-z]{20,}`), func(s string, m span) (span, bool) {
		if !tokenStart(s, m.start) {
			return m, false
		}
		if rest := base58Next.FindStringSubmatchIndex(s[m.end:]); rest != nil && m.end-m.start+rest[3]-rest[2] == extendedKeyChars {
			return span{m.start, m.end + rest[3]}, true
		}
		return m, m.end-m.start >= 50
	}},
	// WIF, the form of Bitcoin and its relatives, and its variant with a
	// password (BIP 38).
	{regexp.MustCompile(`[1-9A-HJ-NP-Za-km-z]{51,58}`), func(s string, m span) (span, bool) {
		return m, whole58(s, m) && isWIF(s[m.start:m.end])
	}},
	// Solana: the seed and its public key. As a list of bytes: findByteLists.
	{regexp.MustCompile(`[1-9A-HJ-NP-Za-km-z]{80,88}`), func(s string, m span) (span, bool) {
		return m, whole58(s, m) && isKeyPair(decode58(s[m.start:m.end]))
	}},
}

// byteList is numbers with commas between them. All of them at once: trying
// again from every number would be slow.
var byteList = regexp.MustCompile(`(?:\[ *)?[0-9]+(?: *, *[0-9]+)+(?: *,)?(?: *\])?`)

// findByteLists finds the lists of 64 numbers that are a Solana key.
func findByteLists(s string) []span {
	var out []span
	for _, loc := range byteList.FindAllStringIndex(s, -1) {
		if strings.Count(s[loc[0]:loc[1]], ",") < ed25519.PrivateKeySize-1 {
			continue
		}
		var key []byte
		for _, n := range digits.FindAllString(s[loc[0]:loc[1]], -1) {
			b, err := strconv.ParseUint(n, 10, 8)
			if err != nil {
				key = nil
				break
			}
			key = append(key, byte(b))
		}
		if isKeyPair(key) {
			out = append(out, span{loc[0], loc[1]})
		}
	}
	return out
}

const extendedKeyChars = 111

var base58Next = regexp.MustCompile(`^(?: {1,4}| ?\\n? {0,4})([1-9A-HJ-NP-Za-km-z]+)(?:[^0-9A-Za-z]|$)`)

func whole58(s string, m span) bool { return tokenStart(s, m.start) && !isAlnum(after(s, m.end)) }

// decode58 returns the bytes that s, which is all base58, stands for.
func decode58(s string) []byte {
	n, radix := new(big.Int), big.NewInt(58)
	for i := range len(s) {
		n.Mul(n, radix)
		n.Add(n, big.NewInt(int64(strings.IndexByte(base58, s[i]))))
	}
	zeros := len(s) - len(strings.TrimLeft(s, "1"))
	return append(make([]byte, zeros), n.Bytes()...)
}

// isWIF reports whether s is a version byte, 32 bytes of a key, perhaps a 1 for
// a compressed public key, and a checksum. The version is that of the coin.
func isWIF(s string) bool {
	b := decode58(s)
	n := len(b) - 4
	switch {
	case n == 33, n == 34 && b[33] == 1:
	case n == 39 && b[0] == 1 && (b[1] == 0x42 || b[1] == 0x43): // BIP 38
	default:
		return false
	}
	sum := sha256.Sum256(b[:n])
	sum = sha256.Sum256(sum[:])
	return bytes.Equal(sum[:4], b[n:])
}

// isKeyPair reports whether b is an Ed25519 seed followed by its public key. A
// signature, which is as long, is not.
func isKeyPair(b []byte) bool {
	return len(b) == ed25519.PrivateKeySize && bytes.Equal(ed25519.NewKeyFromSeed(b[:ed25519.SeedSize]), b)
}
