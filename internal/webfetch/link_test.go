package webfetch

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

const key = "aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3zA5"

func TestAllowed(t *testing.T) {
	hash := strings.Repeat("a1", 32)
	pad := func(n int) string { return "https://a.example/" + strings.Repeat("字", n-len("https://a.example/")) }
	for _, l := range []string{
		"https://example.com", "http://example.com/", "HTTPS://Example.COM/a", "https://example.com:8443/a?b=c&d#e",
		"https://例子.测试/路径?q=搜索", "https://example.com./", pad(2048), "https://a_b.example.com/",
		// 64 hex digits
		"https://etherscan.io/tx/0x" + hash, "https://suiscan.xyz/mainnet/tx/" + hash, "https://a.example/?tx=0x" + hash,
		// hosts
		"https://8.8.8.8/", "https://172.32.0.1/", "https://100.128.0.1/", "https://[2606:4700:4700::1111]/", "https://localhost.example.com/", "https://10.example.com/", "https://internal.example.com/",
		// not a user and password
		"https://medium.com/@alice/post", "https://example.com:443/@alice", "https://example.com/?q=a:b@c", "https://example.com/bob@example.com",
		// not the name of a secret
		"https://a.example/?page_token=x&sort_key=y&keyword=z&tokens=1&monkey=2&design=3&author=4&passenger=5", "https://etherscan.io/token/0xdac17f958d2ee523a2206206994597c13d831ec7",
		"https://a.example/key=value", "https://a.example/?q=token", "https://a.example/?q=what+is+a+password", "https://a.example/#key-concepts", "https://a.example/?q=100%&r=%zz",
		"https://a.example/sk-hynix-hbm4-2026",
		"https://a.example/config#password", "https://a.example/api#api-key", "https://a.example/#什么是-token", "https://a.example/?q=C%23+secret", "https://a.example/?token",
		"https://a.example/swap?inputToken=x&outputToken=y&token0=a&token1=b&token2=c&auth0=d&key1=e", "https://二〇二四.中国/", "https://🇺🇸.example.com/", "https://データ.example.com/", "https://a.example/?u=https://b.example&mail=bob@example.com",
		"https://a.example/?u=" + url.QueryEscape("https://b.example/?u="+url.QueryEscape("https://c.example/a b")),
		// names that are as common for something else, with an ordinary value
		"https://a.example/?key=c-major", "https://a.example/?key=Am", "https://a.example/?key=F-sharp+minor", "https://a.example/?key=c%20major", "https://a.example/?key=c%252Dmajor", "https://a.example/?key=手机", "https://a.example/?key=" + url.QueryEscape("手机"), "https://a.example/?key=",
		"https://a.example/?key=" + strings.Repeat("a", 24),
		"https://a.example/?code=600519", "https://a.example/?code=USD", "https://a.example/?code=zh-Hans", "https://a.example/?code=B08N5WRWNW", "https://a.example/?code=not_found",
		"https://a.example/?sid=26/12/28/1234567", "https://a.example/?ticket=PROJ-1234", "https://a.example/?session_id=1042", "https://a.example/?ticket=INFRA-12345", "https://a.example/?code=SKU-2024-00123", "https://a.example/?code=covid-19-vaccine", "https://a.example/?code=AccessDenied", "https://a.example/?code=INVALID_ARGUMENT",
		"https://a.example/?code=aB3dE5fG7h", "https://a.example/?code=diagnosis+E.11.9.A", "https://a.example/?code=10,20,30,40,50", "https://a.example/?code=10:20:30:40:50", "https://a.example/?code=C%23", "https://a.example/?key=F%23m", "https://a.example/?key=B♭", "https://a.example/?key=F♯", "https://a.example/?key=don't", "https://a.example/?key=हिन्दी", "https://a.example/?key=c%252525252Dmajor", "https://a.example/?key=हिन्दीहिन्दीहिन्दी",
		"https://a.example/?code=ERR_INCOMPLETE_CHUNKED_ENCODING", "https://a.example/?error_code=DEPTH_ZERO_SELF_SIGNED_CERT", "https://a.example/?code=urn:ogc:def:crs:EPSG::4326", "https://a.example/?geocode=37.781157,-122.398720,1mi", "https://a.example/?unicode=%E2%9C%93", "https://a.example/?laptop=x1&ssid=home", "https://a.example/?zipcode=94105-1234&countrycode=x&inside=" + key,
	} {
		if !allowed(l) {
			t.Errorf("refused %.100s", l)
		}
	}

	refused := map[string][]string{
		"format": {"", "example.com", "//example.com/", "ftp://example.com/", "file:///etc/passwd", "javascript:alert(1)", "https:example.com", "https://", "https:///a", "https://:80/",
			pad(2049), " https://example.com/", "https://example.com/ ", "https://example.com/a b", "https://example.com/\n", "https://example.com\\@10.0.0.5/", "https://example.com/\xff", "https://example.com/\ufffd", "https://example.com/\x01", "https://a.example:port/"},
		"user": {"https://u:p@example.com/", "https://u@example.com/", "https://:p@example.com/", "https://@example.com/",
			"https://a.example/?u=https://u:p@b.example/", "https://a.example/?u=https://u@b.example/",
			"https://a.example/?u=https://u:p&w@b.example/", "https://a.example/?u=" + url.QueryEscape("https://u:p&w@b.example/"),
			`https://a.example/?u=https:\\u:p@b.example/`, `https://a.example/?u=https:/\u:p@b.example/`, `https://a.example/?u=https:\/\/u:p@b.example\/`, "https://a.example/?u=https%3A%5C%5Cu:p@b.example/", "https://a.example/?u=" + url.QueryEscape("https://u:p@b.example/")},
		"host": {"https://localhost/", "https://LOCALHOST:8080/", "https://localhost./", "https://a.localhost/", "https://router/", "https://db.internal/", "https://nas.local/", "https://nas.home.arpa/", "https://ｌｏｃａｌｈｏｓｔ/", "https://local\u200bhost/",
			"https://127.0.0.1/", "https://127.8.8.8/", "https://127.0.0.1./", "https://127。0。0。1/", "https://１０.0.0.5/", "https://127.1/", "https://2130706433/", "https://0x7f000001/", "https://0x7f.0.0.0x1/", "https://0177.0.0.1/", "https://010.0.0.5/",
			"https://10.0.0.5/", "https://172.16.0.1/", "https://172.31.255.255/", "https://192.168.1.1:80/", "https://169.254.169.254/", "https://100.64.0.1/", "https://0.0.0.0/", "https://198.18.0.1/", "https://224.0.0.1/", "https://255.255.255.255/", "https://1.2.3.4.5/", "https://1.2.3.256/",
			"https://[::1]/", "https://[::]/", "https://[fe80::1]/", "https://[fe80::1%25eth0]/", "https://[fd00::1]/", "https://[::ffff:10.0.0.5]/", "https://[::ffff:7f00:1]/", "https://[64:ff9b::a00:5]/", "https://[2002:a00:5::]/", "https://[ff02::1]/",
			"https://192.0.0.8/", "https://192.0.2.1/", "https://198.51.100.1/", "https://203.0.113.5/", "https://[2001::1]/", "https://[2001:db8::1]/", "https://[3fff::1]/",
			"https://a.localdomain/", "https://a.intranet/", "https://a.lan/", "https://a.home/", "https://a.corp/", "https://a.private/",
			"https://10.0.0.⑤/", "https://a.ⓛocalhost/", "https://db.ⅰnternal/", "https://a.𝐥ocalhost/", "https://a.loc\u034falhost/", "https://a.ˡocalhost/", "https://db.ⁱnternal/", "https://a.localhoſt/", "https://a.ₗocal/", "https://a.ᵖrivate/", "https://10.0.0.🯵/", "https://a.ℓocal/", "https://a.🄻ocal/", "https://a.ﬁ/", "https://a.㏂/"},
		"key": {"https://a.example/sk-" + key, "https://a.example/ghp_" + key + "/x", "https://a.example/?q=sk-" + key, "https://a.example/?q=%73k-" + key, "https://a.example/?q=%2573k-" + key, "https://a.example/#sk-" + key,
			"https://a.example/%25252525252541"},
	}
	for _, name := range []string{"token", "access_token", "api_key", "sig", "signature", "secret", "password",
		"TOKEN", "Api-Key", "apiKey", "X-Amz-Signature", "X-Amz-Credential", "X-Amz-Security-Token", "X-Goog-Signature", "AWSAccessKeyId", "client_secret", "refresh_token", "id_token", "auth", "pwd", "sign", "token[]",
		"private_token", "csrf_token", "bot_token", "password1", "api_key_id", "secrets", "passcode", "passwd", "passphrase", "subscription-key", "jwt", "bearer",
		"secret_token", "xsrf_token", "verification_token", "confirmation_token", "invite_token", "x-api-token", "my_api_token", "github_token", "user_token", "login_token", "reset_token", "session_token", "bearer_token", "auth_token",
		"authorization", "pass", "app_key", "x-auth-key", "secret_key", "private_key", "access_key", "credentials",
		"otp", "OTP", "totp", "email_otp", "otp_token", "oauth_verifier", "code_verifier", "access_code", "accessCode", "auth_code", "authorization_code", "verification_code", "otp_code",
		"%74oken", "%2574oken", "api%5Fkey", "acce%73s_token"} {
		refused["parameter"] = append(refused["parameter"], "https://a.example/?"+name+"=x", "https://a.example/p?a=1&"+name+"=x&b=2")
	}
	// Names that are as common for something else, with the value of a secret.
	for _, name := range []string{"code", "CODE", "sid", "ticket", "session_id", "sessionid", "JSESSIONID", "PHPSESSID", "ASP.NET_SessionId", "key", "%63ode", "code[]", "code2", "session", "sess", "login_code", "reset_code", "oobCode", "service_ticket", "laravel_session", "session_key", "connect.sid", "user_session"} {
		for _, value := range []string{key, "3f2a9c81d04be7665a10", "ST-1856339-aA5Yuvrxzpv8Tau1cYQ7", "4/0AX4XfWhq7Zt9Lk2", "4%252F0AX4XfWhq7Zt9Lk2", strings.Repeat("7", 25), strings.Repeat("a", 25), "abcdeFGhijk", "AbCdefghijk", "a1b2c3d4e5f", "ab~cd", "AccessDeniedToIt", "a-" + strings.Repeat("b", 25), "0b9f6a1e-52c4-4d7a-9e38-7c1d2f5a6b80"} {
			refused["value"] = append(refused["value"], "https://a.example/?"+name+"="+value, "https://a.example/p?a=1&"+name+"="+value+"&b=2", "https://a.example/#"+name+"="+value,
				"https://a.example/?u="+url.QueryEscape("https://b.example/?"+name+"="+value))
		}
	}
	for _, value := range []string{"hunter2", "123456", "2026-12-28", "aBcD", "AccessDenied", "correct-horse-battery-staple"} { // "key" takes words only
		refused["value"] = append(refused["value"], "https://a.example/?key="+value)
	}
	refused["value"] = append(refused["value"], "https://a.example/p;jsessionid=0A1B2C3D4E5F60718293A4B5C6D7E8F9?a=1")
	refused["parameter"] = append(refused["parameter"], "https://a.example/#access_token=x", "https://a.example/#/cb?token=x", "https://a.example/?a=1;token=x", "https://a.example/p;token=x",
		"https://a.example/?a=1%26token=x", "https://a.example/?u="+url.QueryEscape("https://b.example/?token=x"), "https://a.example/?u="+url.QueryEscape("https://b.example/?u="+url.QueryEscape("https://c.example/?token=x")))
	for rule, links := range refused {
		for _, l := range links {
			if allowed(l) {
				t.Errorf("%s: allowed %.100q", rule, l)
			}
		}
	}
}

// TestAllowedIsFast uses links of the greatest length built to be slow.
func TestAllowedIsFast(t *testing.T) {
	for _, unit := range []string{"密码=", "&password", "&key=%2541", "&code=a-", "sk-", "sk-aaaaaaaaaaaaaaaa-", "eyJaaaaaaaa.", "%2525252573k-", "%2525252541", "%", "%25", "://", "://a:", "&", "a"} {
		l := "https://a.example/%2525252541?" // the escape makes for the most rounds
		for len([]rune(l+unit)) <= maxLinkChars {
			l += unit
		}
		start := time.Now()
		allowed(l)
		d := time.Since(start)
		t.Logf("%-24q %v", unit, d)
		if d > 10*time.Second { // it takes up to 60ms, and a few seconds with -race on a busy machine
			t.Errorf("%q repeated: %v", unit, d)
		}
	}
}
