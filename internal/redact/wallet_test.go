package redact

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"testing"
	"unicode"
)

func encode58(b []byte) string {
	n, radix, digit := new(big.Int).SetBytes(b), big.NewInt(58), new(big.Int)
	var out []byte
	for n.Sign() > 0 {
		n.DivMod(n, radix, digit)
		out = append(out, base58[digit.Int64()])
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

func check58(b ...byte) string {
	sum := sha256.Sum256(b)
	sum = sha256.Sum256(sum[:])
	return encode58(append(b, sum[:4]...))
}

func joinBytes(b []byte, sep string) string {
	var s []string
	for _, c := range b {
		s = append(s, fmt.Sprint(c))
	}
	return strings.Join(s, sep)
}

func TestWalletKeys(t *testing.T) {
	// The examples of the Bitcoin wiki, in parts for the secret scanners.
	const wif = "5HueCGU8rMjxEXxiPuD5" + "BDku4MkFqeZyd4dZ1jvhTVqvbTLvyTJ"
	const wifShort = "KwdMAjGmerYanjeui5SHS7Jk" + "mpZvVipYvB2LJGU1ZxJwYvP98617"
	const bip38 = "6PRVWUbkzzsbcVac2qwfss" + "oUJAN1Xhrg6bNk8J7Nzm5H7kxEbn2Nh2ZoGg"
	const xprv = "xpr" + "v9s21ZrQH143K3QTDL4LXw2F7HEK3wJUD2nW2nRk4stbPy6cq3jPPqjiChkVvvNKmPGJxWUtg6LnF5kejMRNNU3TGtRBeJgk33yuGBxrMPHi"

	seed := sha256.Sum256([]byte("a seed"))
	pair := ed25519.NewKeyFromSeed(seed[:])
	solana := encode58(pair)
	signature := ed25519.Sign(pair, []byte("x"))
	public := pair.Public().(ed25519.PublicKey)
	leadingZero := sha256.Sum256([]byte("another"))
	leadingZero[0] = 0

	for name, key := range map[string]string{
		"wif": wif, "wif, compressed": wifShort, "bip 38": bip38, "xprv": xprv, "zprv": "z" + xprv[1:], "xprv cut off": xprv[:70],
		"wif of another coin": check58(append([]byte{0xB0}, seed[:]...)...),
		"bip 38, other kind":  check58(append([]byte{1, 0x43, 0}, append(seed[:], seed[:4]...)...)...),
		"solana":              solana, "solana, seed from 0": encode58(ed25519.NewKeyFromSeed(leadingZero[:])),
		"solana bytes": "[" + joinBytes(pair, ",") + "]", "solana bytes, spaced": "[ " + joinBytes(pair, ", ") + " ]", "solana bytes, bare": joinBytes(pair, ","),
	} {
		for _, c := range []testCase{{in: key + " import", want: "import"}, {in: "导入" + key + "失败", want: "导入 失败"}, {in: "key=" + key, want: "key="}} {
			c.types = one(Secret)
			t.Run(name, func(t *testing.T) { checkCase(t, c) })
		}
	}

	bad := []byte(wif)
	bad[20]++
	for name, in := range map[string]string{
		"wif with a typo":     string(bad) + " x",
		"xpub":                "xpub661MyMwAqRbcFtXgS5sYJABqqG9YLmC4Q1Rdap9gSE8NqtwybGhePY2gZ29ESFjqJoCu1Rupje8YtGqsefD265TMg7usUDFdp6W1EGMcet8 x",
		"xprv, too short":     xprv[:40] + " x",
		"xprv in a question":  "what is an xprv key",
		"solana signature":    encode58(signature) + " tx",
		"solana address":      encode58(public) + " balance",
		"signature bytes":     "[" + joinBytes(signature, ",") + "]",
		"64 small numbers":    strings.Repeat("1,", 63) + "1 x",
		"numbers over a byte": fmt.Sprint(int(pair[0])+256) + "," + joinBytes(pair[1:], ","),
		"65 bytes":            joinBytes(pair, ",") + ",1",
		"bitcoin address":     "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa whois",
	} {
		t.Run(name, func(t *testing.T) { checkCase(t, testCase{in: in, want: in}) })
	}
	if !HasKey("https://a.example/?q="+wif) || !HasKey("https://a.example/?k="+joinBytes(pair, ",")) || !HasKey("https://a.example/"+solana) || HasKey("https://solscan.io/tx/"+encode58(signature)) {
		t.Error("HasKey is wrong about wallet keys")
	}
}

func TestSplitHex(t *testing.T) {
	groups := func(size int, sep string) string {
		var out []string
		for i := 0; i < 64; i += size {
			out = append(out, hex64[i:i+size])
		}
		return strings.Join(out, sep)
	}
	for _, size := range []int{8, 16, 32} {
		for _, sep := range []string{" ", "\n", "\r\n", "-", "\n  "} {
			checkCase(t, testCase{in: "key 0x" + groups(size, sep) + " import", want: "key import", types: one(HexSecret)})
			checkCase(t, testCase{in: "导入" + strings.ToUpper(groups(size, sep)) + "失败", want: "导入 失败", types: one(HexSecret)})
		}
	}
	checkCase(t, testCase{in: "pk" + hex64 + " who", want: "pk who", types: one(HexSecret)})
	checkCase(t, testCase{in: "z" + hex64 + "z who", want: "z z who", types: one(HexSecret)})
	md5 := hex64[:32]
	for _, in := range []string{
		md5 + " md5", md5 + " " + md5 + " " + md5 + " list", md5 + " and " + md5,
		groups(16, " ") + " " + hex64[:16], "x" + groups(32, " "),
		"4c0883a6-9102-937d-6231-471b5dbb6204 uuid", strings.Repeat("20240101 ", 7) + "20240101 days",
	} {
		checkCase(t, testCase{in: in, want: in})
	}
}

func TestMoreSecrets(t *testing.T) {
	const r = "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8s9T0"
	for _, c := range []testCase{
		{in: "my password is: hunter2 help", want: "my password is help"},
		{in: "Password is：hunter2", want: "Password is"},
		{in: "pw: hunter2 login", want: "pw login"},
		{in: "口令：hunter2 登录", want: "口令 登录"},
		{in: "口令是: hunter2", want: "口令是"},
		{in: "AccountName=x;AccountKey=" + r + "== azure", want: "AccountName=x;AccountKey azure"},
		{in: "curl -H 'Authorization: Basic YWRtaW46aHVudGVyMg==' 401", want: "curl -H 'Authorization: ' 401"},
		{in: "https://a.blob.core.windows.net/c/f?sv=2022&sig=" + r + "%3D 403", want: "https://a.blob.core.windows.net/c/f?sv=2022 403"},
		{in: "https://hooks.slack.com/services/T0000/B0000/" + r + " error", want: "https:// error"},
		{in: "https://discord.com/api/webhooks/123456789/" + r + " error", want: "https:// error"},
	} {
		c.types = one(Secret)
		checkCase(t, c)
	}
	for _, in := range []string{
		"password is: what to do", "what is the password is incorrect error", "KPW: 120500 to usd", "pw: how to reset", "口令：是什么意思",
		"authorization: basic authentication tutorial", "https://hooks.slack.com/services docs", "f?sig=abc",
	} {
		checkCase(t, testCase{in: in, want: in})
	}
}

// TestOtherDigits checks every decimal digit of Unicode: a number written with
// them is found like any other.
func TestOtherDigits(t *testing.T) {
	n := 0
	for r := rune(0x80); r <= unicode.MaxRune; r++ {
		if unicode.IsDigit(r) {
			if got := asciiDigit(r); got != '0'+rune(n%10) {
				t.Fatalf("%U is %q, want %d", r, got, n%10)
			}
			n++
		}
	}
	if n < 600 {
		t.Errorf("only %d digits", n)
	}
	other := func(s string, zero rune) string {
		return string(bytes.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return zero + r - '0'
			}
			return r
		}, []byte(s)))
	}
	for _, zero := range []rune{0x0660, 0x06F0, 0x0966, 0xFF10, 0x1D7CE} {
		checkCase(t, testCase{in: other("+971 50 123 4567", zero) + " who", want: "who", types: one(Phone)})
		checkCase(t, testCase{in: other("4111 1111 1111 1111", zero) + " declined", want: "declined", types: one(BankCard)})
	}
	checkCase(t, testCase{in: "عام ٢٠٢٦", want: "عام ٢٠٢٦"})
}
