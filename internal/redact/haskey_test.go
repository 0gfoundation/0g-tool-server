package redact

import (
	"strings"
	"testing"
	"time"
)

func TestHasKey(t *testing.T) {
	random := "aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3zA5"
	for _, s := range []string{
		"https://a.example/sk-" + random, "https://a.example/?q=ghp_" + random, "x%3Dsk-" + random,
		"https://api.telegram.org/bot123456789:AA" + random[:33] + "/getMe",
		"https://a.example/eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc", "https://a.example/ＡＫＩＡIOSFODNN7EXAMPL3",
	} {
		if !HasKey(s) {
			t.Errorf("HasKey(%q) = false", s)
		}
	}
	for _, s := range []string{
		"", "https://a.example/tx/0x" + strings.Repeat("a1", 32), "https://a.example/" + strings.Repeat("a1", 32),
		"https://a.example/sk-hynix-hbm4-2026", "password=hunter2", "bob@example.com", "10.0.0.5",
	} {
		if HasKey(s) {
			t.Errorf("HasKey(%q) = true", s)
		}
	}
}

// longLinks are built to make the patterns try as often as they can.
func longLinks() map[string]string {
	m := map[string]string{}
	for _, unit := range []string{
		"密码=", "password=", "sk-", "sk-a", "sk-aaaaaaaaaaaaaaaa-", "sk_live_", "eyJ", "eyJaaaaaaaa.", "eyJaaaaaaaa.aaaaaaaa.", "asian", "AKIA", "1,", "255, ", "xprv", "5H", "&sig=", "xoxb-", "SG.", "%73k-", "a", "1", "-",
	} {
		m[unit] = strings.Repeat(unit, 2048/len([]rune(unit)))
	}
	return m
}

func TestHasKeyIsFast(t *testing.T) {
	for unit, s := range longLinks() {
		start := time.Now()
		HasKey(s)
		d := time.Since(start)
		t.Logf("%-24q %v", unit, d)
		if d > 10*time.Second { // it takes about 30ms, and 1 to 3s with -race on a busy machine
			t.Errorf("%q repeated: %v", unit, d)
		}
	}
}
