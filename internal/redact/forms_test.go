package redact

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
)

// TestForms has the spellings in which code and documents hold the secrets of
// wallet_test.go, and what only looks like them.
func TestForms(t *testing.T) {
	const login = "YWRtaW46aHVudGVyMg==" // admin:hunter2
	const r = "a1B2c3D4e5F6g7H8i9J0k1L2"
	seed := sha256.Sum256([]byte("a seed"))
	pair := ed25519.NewKeyFromSeed(seed[:])
	list := "[\n"
	for i := 0; i < 64; i += 16 {
		list += "    " + joinBytes(pair[i:i+16], ", ") + ",\n"
	}
	xprv := "xpr" + "v9s21ZrQH143K3QTDL4LXw2F7HEK3wJUD2nW2nRk4stbPy6cq3jPPqjiChkVvvNKmPGJxWUtg6LnF5kejMRNNU3TGtRBeJgk33yuGBxrMPHi"

	for _, in := range []string{
		"headers.set('Authorization', 'Basic " + login, `("Authorization", "Basic ` + login, "\"Authorization\": `Basic " + login,
		`{\"Authorization\": \"Basic ` + login, "authorization=Basic%20" + login, "Proxy-Authorization: Basic " + login,
		`headers["Authorization"] = "Basic ` + login, `'Authorization' => 'Basic ` + login, `{"key":"Authorization","value":"Basic ` + login, `"Basic " + "` + login,
		xprv[:30] + "\n" + xprv[30:], xprv[:60] + `\n` + xprv[60:],
		"https://discord.com/api/webhooks/123456789/aBcdEf-ghIjk_lmNop-qrStu9vw-xyZab/messages/123456789", "https://hooks.slack.com/services/T00/B00/aBcdEfghIjklmNopqrStuvwx",
		list + "]", xprv[:60] + "\n" + xprv[60:],
		`https:\/\/hooks.slack.com\/services\/T00\/B00\/` + r, "https%3A%2F%2Fhooks.slack.com%2Fservices%2FT00%2FB00%2F" + r,
		"https://hooks.slack.com/workflows/T00/A00/1/" + r, "https://hooks.slack.com/triggers/T00/1/" + r, "https://discordapp.com/api/webhooks/123456789/" + r,
		`https://a.blob.core.windows.net/f?sv=1\u0026sig=` + r + r, "https://a.blob.core.windows.net/f?sv=1&amp;sig=" + r + r,
		"password  is: hunter2", "pw is: hunter2", "token=abc,pw: hunter2", "token=abc,口令：hunter2",
	} {
		got := Redact(in + " who")
		if len(got.Redactions) != 1 || got.Redactions[0].Type != Secret {
			t.Errorf("Redact(%q) removed %v", in, got.Redactions)
		}
		for _, secret := range []string{login, r, "hunter2", xprv[60:], joinBytes(pair[60:], ", ")} {
			if strings.Contains(got.Query, secret) {
				t.Errorf("Redact(%q) = %q", in, got.Query)
			}
		}
		if !strings.HasSuffix(got.Query, "who") {
			t.Errorf("Redact(%q) = %q, want the end kept", in, got.Query)
		}
	}
	for _, c := range []testCase{
		{in: hex64[:32] + `\n` + hex64[32:] + " who", want: "who", types: one(HexSecret)},
		{in: "0x" + hex64 + "api_key=QQzz12345 who", want: "api_key who", types: map[Type]int{HexSecret: 1, Secret: 1}},
		{in: hex64 + hex64 + "z who", want: "z who", types: one(HexSecret)},
		{in: "٢٠٢٤4111 1111 1111 1111 who", want: "٢٠٢٤ who", types: one(BankCard)},
		{in: "٢٠٢٤\u200f10.0.0.5 who", want: "٢٠٢٤\u200f who", types: one(PrivateIP)},
		{in: "password=Tr0ub4dor/pw:letmein who", want: "password who", types: one(Secret)},
		{in: "password=Abc/口令：letmein who", want: "password who", types: one(Secret)},
		{in: "https://a.example/?pw=hunter2&id=5 who", want: "https://a.example/?pw &id=5 who", types: one(Secret)},
		{in: xprv + " " + hex64 + " who", want: "who", types: map[Type]int{Secret: 1, HexSecret: 1}},
		{in: xprv + " 1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa who", want: "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa who", types: one(Secret)},
		{in: "13800138000१२ who", want: "१२ who", types: one(Phone)},
		{in: "10.0.0.5१२ who", want: "१२ who", types: one(PrivateIP)},
	} {
		checkCase(t, c)
	}
	for _, in := range []string{
		"kmeans pw=euclidean", "pw=1000 laser pulse", "淘口令：￥abc123DEF￥ 怎么打开",
		"https://hooks.slack.com/services/tutorial-how-to-create-webhooks", "https://hooks.slack.com/services/T00000000/B00000000/" + strings.Repeat("X", 24),
		"https://a.example/a.jpg?pw=1000&ph=800x600", "https%3A%2F%2Fhooks.slack.com%2Fservices%2Fdocumentation",
		"https%3A%2F%2Fhooks.slack.com%2Fservices%2FT00000000%2FB00000000%2FXXXXXXXXXXXXXXXXXXXXXXXX", "https://hooks.slack.com/services/How-To-Create-Your-Webhooks",
		"basic authentication vs bearer, basic training camp", "visualbasic " + login, "basic " + base64.StdEncoding.EncodeToString([]byte("just some text")),
		hex64[:32] + `\n` + hex64[32:] + `\n` + hex64[:32],
		"md5sum " + hex64[:32] + ", " + hex64[32:] + " " + hex64[:32], hex64[:32] + ", " + hex64[32:] + " " + hex64[:32], hex64[:32] + " " + hex64[32:] + ", " + hex64[:32], "xx" + xprv, wrongCompression(seed[:]),
	} {
		checkCase(t, testCase{in: in, want: in})
	}
}

// wrongCompression is a WIF in all but the byte after the key, which must be 1.
func wrongCompression(seed []byte) string {
	return check58(append(append([]byte{0x80}, seed...), 2)...)
}
