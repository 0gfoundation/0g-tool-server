package redact

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// All secrets below are made up or published examples. Vendor keys are built
// by concatenation so that secret scanners do not flag this file.
const (
	hex64 = "4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318"
	// The all-"abandon" phrase is the BIP-39 reference vector.
	phrase12 = "legal winner thank year wave sausage worth useful legal winner thank yellow"
	b64line  = "MIIEowIBAAKCAQEA1c7vXr0Yq2bGZk5mTn8sQwE3rT6yU9iO"
	// 11010519491231002X is the example in the GB 11643 standard.
	chinaIDExample = "11010519491231002X"
)

type testCase struct {
	name, in, want string
	types          map[Type]int
}

func one(t Type) map[Type]int { return map[Type]int{t: 1} }

var removed = []testCase{
	// email
	{"email", "what is jane.doe+x@example.co.uk known for", "what is known for", one(Email)},
	{"email inside Chinese", "我的邮箱a@b.com怎么注册", "我的邮箱 怎么注册", one(Email)},
	{"email with accent", "josé@example.com leak", "leak", one(Email)},
	{"email full-width", "ｊａｎｅ＠ｅｘａｍｐｌｅ．ｃｏｍ leak", "leak", one(Email)},
	{"email zero-width", "ja\u200bne@exam\u200bple.com leak", "leak", one(Email)},
	{"email local part is a phone", "13800138000@qq.com 是谁", "是谁", one(Email)},
	{"two emails", "a@b.com b@c.com breach", "breach", map[Type]int{Email: 2}},

	// phone
	{"china mobile", "13800138000 是哪里的号码", "是哪里的号码", one(Phone)},
	{"china mobile glued to Chinese", "手机13800138000归属地", "手机 归属地", one(Phone)},
	{"china mobile glued to label", "tel13800138000 归属地", "tel 归属地", one(Phone)},
	{"china mobile grouped", "138 0013 8000 归属地", "归属地", one(Phone)},
	{"china mobile +86", "+86 138-0013-8000 归属地", "归属地", one(Phone)},
	{"china mobile 86", "8613800138000 归属地", "归属地", one(Phone)},
	{"china mobile 0086", "0086 13800138000 归属地", "归属地", one(Phone)},
	{"china mobile full-width", "１３８００１３８０００ 归属地", "归属地", one(Phone)},
	{"china mobile en dash", "138–0013–8000 归属地", "归属地", one(Phone)},
	{"two mobiles", "13800138000 13900139000 归属地", "归属地", map[Type]int{Phone: 2}},
	{"china landline", "010-62345678 是谁", "是谁", one(Phone)},
	{"us international", "who called from +1 (415) 555-0123 today", "who called from today", one(Phone)},
	{"us keeps the following number", "+14155550123 2026 scam", "2026 scam", one(Phone)},
	{"uk international", "+44 20 7946 0958 who is this", "who is this", one(Phone)},
	{"uk 00 prefix", "0044 20 7946 0958 who is this", "who is this", one(Phone)},
	{"singapore", "+6591234567 scam", "scam", one(Phone)},
	{"phone in a URL", "https://wa.me/8613800138000 scam", "https://wa.me/ scam", one(Phone)},

	// id and card
	{"china id", chinaIDExample + " 哪里人", "哪里人", one(IDNumber)},
	{"china id lower x", "身份证11010519491231002x哪里人", "身份证 哪里人", one(IDNumber)},
	{"china id grouped", "110105 19491231 002X 哪里人", "哪里人", one(IDNumber)},
	{"card", "is 4111111111111111 a test card", "is a test card", one(BankCard)},
	{"card grouped", "4111 1111 1111 1111 declined", "declined", one(BankCard)},
	{"card hyphens", "4111-1111-1111-1111 declined", "declined", one(BankCard)},
	{"card two spaces", "4111  1111  1111  1111 declined", "declined", one(BankCard)},
	{"amex", "3782 822463 10005 declined", "declined", one(BankCard)},
	{"unionpay 19 digits", "6222021234567890128 开户行", "开户行", one(BankCard)},
	{"card after a year", "2026 4111 1111 1111 1111 declined", "2026 declined", one(BankCard)},
	{"card after a model number", "iphone15 4111 1111 1111 1111 declined", "iphone15 declined", one(BankCard)},
	{"card before a glued number", "4111 1111 1111 1111 3ds declined", "3ds declined", one(BankCard)},

	// secrets
	{"openai style key", "error with " + "sk-" + "proj-Ab12Cd34Ef56Gh78Ij90", "error with", one(Secret)},
	{"router management key", "mk-" + "a1b2c3d4e5f6a7b8c9d0 rejected", "rejected", one(Secret)},
	{"key glued to Chinese", "密钥" + "sk-" + "a1b2c3d4e5f6a7b8c9d0无效", "密钥 无效", one(Secret)},
	{"github token", "gh" + "p_" + strings.Repeat("a1B2", 9) + " bad credentials", "bad credentials", one(Secret)},
	{"aws key id", "AKIA" + "IOSFODNN7EXAMPLE access denied", "access denied", one(Secret)},
	{"google key", "AI" + "za" + strings.Repeat("a1B2c", 7) + " quota", "quota", one(Secret)},
	{"telegram bot token", "123456789:" + "AA" + strings.Repeat("a1B", 11) + " not found", "not found", one(Secret)},
	{"jwt", "decode eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.abc-DEF_123 online", "decode online", one(Secret)},
	{"bearer", "curl Authorization: Bearer abcdef0123456789abcdef 401", "curl Authorization: 401", one(Secret)},
	{"pem", "-----BEGIN RSA PRIVATE KEY-----\n" + b64line + "\n-----END RSA PRIVATE KEY----- invalid format", "invalid format", one(Secret)},
	{"pem cut off", "invalid format -----BEGIN PRIVATE KEY-----\n" + b64line + "\n" + b64line, "invalid format", one(Secret)},
	{"pem from json", `-----BEGIN PRIVATE KEY-----\n` + b64line + `\n` + b64line + " invalid", "invalid", one(Secret)},

	// hex and mnemonic
	{"private key", "0x" + hex64 + " balance", "balance", one(HexSecret)},
	{"private key without 0x", "导入" + strings.ToUpper(hex64) + "失败", "导入 失败", one(HexSecret)},
	{"128 hex digits", hex64 + hex64 + " ed25519", "ed25519", one(HexSecret)},
	{"mnemonic", "recover " + phrase12 + " metamask", "recover metamask", one(Mnemonic)},
	{"mnemonic upper, commas", strings.ToUpper(strings.ReplaceAll(phrase12, " ", ", ")) + " metamask", "metamask", one(Mnemonic)},
	{"mnemonic numbered", "1. legal 2. winner 3. thank 4. year 5. wave 6. sausage 7. worth 8. useful 9. legal 10. winner 11. thank 12. yellow", "", one(Mnemonic)},

	// private ip
	{"10/8", "ssh 10.1.2.3 refused", "ssh refused", one(PrivateIP)},
	{"172.16/12 with port", "http://172.20.0.5:8080 refused", "refused", one(PrivateIP)},
	{"192.168/16 with prefix", "route 192.168.31.0/24 missing", "route missing", one(PrivateIP)},
	{"cgnat", "100.100.1.2 tailscale", "tailscale", one(PrivateIP)},
	{"ipv6 unique local", "ping fd12:3456:789a::1 fails", "ping fails", one(PrivateIP)},

	{"ip after a label", "ip:10.1.2.3 连不上", "ip: 连不上", one(PrivateIP)},
	{"ip after a full-width colon", "服务器IP：192.168.31.5 连不上", "服务器IP： 连不上", one(PrivateIP)},
	{"ip between colons", "tcp:192.168.31.5:3306 refused", "tcp: refused", one(PrivateIP)},
	{"ip before a path", "10.1.2.3/2026/report missing", "/2026/report missing", one(PrivateIP)},
	{"ip url only", "https://10.1.2.3", "", one(PrivateIP)},
	{"ipv6 before a colon", "dial tcp fd12:3456:789a::1: no route", "dial tcp : no route", one(PrivateIP)},
	{"ipv6 after a label", "addr:fd12:3456:789a::1 fails", "addr: fails", one(PrivateIP)},

	// found in review: numbers
	{"mobile 5-6", "13800 138000 归属地", "归属地", one(Phone)},
	{"mobile 4-4-3", "1380 0138 000 归属地", "归属地", one(Phone)},
	{"mobile dots", "138.0013.8000 归属地", "归属地", one(Phone)},
	{"mobile after vx", "vx13800138000 是谁", "vx 是谁", one(Phone)},
	{"mobiles in a list", "1.13800138000 2.13900139000 归属地", "1. 2. 归属地", map[Type]int{Phone: 2}},
	{"landline split", "010-6234-5678 是谁", "是谁", one(Phone)},
	{"landline spaces", "021 6234 5678 是谁", "是谁", one(Phone)},
	{"landline parentheses", "(010) 62345678 是谁", "是谁", one(Phone)},
	{"landline unbroken", "01062345678 是谁", "是谁", one(Phone)},
	{"landline 4-digit area", "0571-87654321 是谁", "是谁", one(Phone)},
	{"landline 4-digit area, space", "0571 87654321 是谁", "是谁", one(Phone)},
	{"singapore keeps the year", "+65 9123 4567 2026 scam", "2026 scam", one(Phone)},
	{"singapore 00", "0065 9123 4567 scam", "scam", one(Phone)},
	{"russia", "+7 912 345-67-89 scam", "scam", one(Phone)},
	{"uk with (0)", "+44 (0)20 7946 0958 scam", "scam", one(Phone)},
	{"italy", "+39 06 1234 5678 scam", "scam", one(Phone)},
	{"plus glued to a word", "call me at+4915112345678 tonight", "call me at tonight", one(Phone)},
	{"id in a list", "1.11010519491231002X 哪里人", "1. 哪里人", one(IDNumber)},
	{"id born after 2000", "110105200001010059 哪里人", "哪里人", one(IDNumber)},
	{"card in a list", "1.4111111111111111 declined", "1. declined", one(BankCard)},
	{"card dots", "4111.1111.1111.1111 declined", "declined", one(BankCard)},
	{"card spaced hyphens", "4111 - 1111 - 1111 - 1111 declined", "declined", one(BankCard)},
	{"card 18 digits, last group of two", "6222 0212 3456 7890 12 开户行", "开户行", one(BankCard)},
	{"card starting with 9", "9558801234567890128 开户行", "开户行", one(BankCard)},
	{"mastercard", "5555555555554444 declined", "declined", one(BankCard)},
	{"mastercard 2-series", "2223003122003222 declined", "declined", one(BankCard)},
	{"diners", "30569309025904 declined", "declined", one(BankCard)},
	{"jcb", "3530111333300000 declined", "declined", one(BankCard)},

	// found in review: text
	{"decomposed accent", "jose\u0301@example.com leak", "leak", one(Email)},
	{"mnemonic glued to Chinese", "我的助记词" + phrase12 + "怎么恢复", "我的助记词 怎么恢复", one(Mnemonic)},
	{"mnemonic as indented json", `["` + strings.ReplaceAll(phrase12, " ", "\",\n    \"") + `"] metamask`, `[" "] metamask`, one(Mnemonic)},
	{"mnemonic Chinese punctuation", strings.ReplaceAll(phrase12, " ", "、") + " metamask", "metamask", one(Mnemonic)},
	{"encrypted pem cut off", "-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0123456789ABCDEF\n\n" + b64line + "\n" + b64line, "", one(Secret)},
	{"pem cut off, short last line", "-----BEGIN PRIVATE KEY-----\n" + b64line + "\nAb12Cd34Ef56Gh7 invalid", "invalid", one(Secret)},
	{"bearer colon", "Bearer: abcdef0123456789abcdef rejected", "rejected", one(Secret)},
	{"bearer quoted", `Bearer "abcdef0123456789abcdef" rejected`, `" rejected`, one(Secret)},

	// one per branch that mutation testing found unguarded
	{"key of letters only", "sk-" + "abcdefghijklmnopqrstuvwx rejected", "rejected", one(Secret)},
	{"ipv6 network", "fd12:3456:: unreachable", "unreachable", one(PrivateIP)},
	{"mobile after an overlapping candidate", "135 2000 13800138000 归属地", "135 2000 归属地", one(Phone)},
	{"mobile with a variation selector", "138\ufe0f00138000 归属地", "归属地", one(Phone)},
	{"mobile with minus signs", "138\u22120013\u22128000 归属地", "归属地", one(Phone)},
	{"mobile with control characters", "138\x010013\x018000 归属地", "归属地", one(Phone)},

	// second review
	{"uk with the domestic 0", "+44 07911 123456 who called", "who called", one(Phone)},
	{"korea with the domestic 0", "+82 010-1234-5678 누구", "누구", one(Phone)},
	{"number before 4G", "+62 812-3456-7890 4G plan", "4G plan", one(Phone)},
	{"number before 24h", "+49 151 2345678 24h Hotline", "24h Hotline", one(Phone)},
	{"landline 4-digit area split", "0571-8765 4321 是谁", "是谁", one(Phone)},
	{"landline 4-digit area parentheses", "(0755) 2345 6789 是哪里", "是哪里", one(Phone)},
	{"landline 12 digits unbroken", "075523456780 是哪里", "是哪里", one(Phone)},
	{"card after a word", "visa4111111111111111 declined", "visa declined", one(BankCard)},
	{"card before a word", "4111111111111111USD declined", "USD declined", one(BankCard)},
	{"id after a word", "sfz11010519491231002X 哪里人", "sfz 哪里人", one(IDNumber)},
	{"id in short groups", "110 105 19491231 002X 哪里人", "哪里人", one(IDNumber)},
	{"shortest random part", "sk-" + "svc-a1b2c3d4e5f6 rejected", "rejected", one(Secret)},
	{"ip after host", "host10.0.0.5 down", "host down", one(PrivateIP)},
	{"ip after server", "server10.0.0.5 down", "server down", one(PrivateIP)},
	{"ip after a word", "ip10.0.0.5 连不上", "ip 连不上", one(PrivateIP)},
	{"cyrillic email", "иван@example.com leak", "leak", one(Email)},
	{"git at another domain", "my email git@example.com", "my email", one(Email)},
	{"jwt after a url escape", "token%3DeyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.abc error", "token%3D error", one(Secret)},
	{"key after a literal newline", `\n` + "sk-" + "a1b2c3d4e5f60718293a error", `\n error`, one(Secret)},
	{"bearer token word", "Bearer token a1b2c3d4e5f60718293a rejected", "rejected", one(Secret)},

	// passwords: assignments
	{"password assigned", "password=hunter2 login error", "password login error", one(Secret)},
	{"password assigned, plain word", "password=letmein login error", "password login error", one(Secret)},
	{"password assigned with spaces", "PASSWORD = hunter login error", "PASSWORD login error", one(Secret)},
	{"passwd", "passwd=hunter2 rejected", "passwd rejected", one(Secret)},
	{"pwd in a longer name", "MYSQL_PWD=letmein rejected", "MYSQL_PWD rejected", one(Secret)},
	{"password with a number", "password2=letmein rejected", "password2 rejected", one(Secret)},
	{"password assigned in Chinese", "密码=letmein登录失败", "密码 登录失败", one(Secret)},
	{"Chinese password assigned", "密码=芝麻开门123 登录失败", "密码 登录失败", one(Secret)},
	{"password full-width sign", "密码＝letmein 登录失败", "密码 登录失败", one(Secret)},
	{"password double quoted", `password="open \"the\" door" rejected`, "password rejected", one(Secret)},
	{"password single quoted", `cfg['password'] = 'open the door' rejected`, "cfg['password rejected", one(Secret)},
	{"password in backquotes", "password=`open the door` rejected", "password rejected", one(Secret)},
	{"password quote left open", `password="letmein rejected`, "password rejected", one(Secret)},
	{"password hash arrow", `'password' => 'letmein' rejected`, "'password rejected", one(Secret)},
	{"password compared", "password==letmein rejected", "password rejected", one(Secret)},
	{"password walrus", "password := letmein rejected", "password rejected", one(Secret)},
	{"password in a URL query", "https://example.com/login?password=letmein&lang=en fails", "https://example.com/login?password &lang=en fails", one(Secret)},
	{"password with an ampersand", "password=let&mein rejected", "password rejected", one(Secret)},
	{"password in a connection string", "Uid=sa;Pwd=letmein;Database=shop timeout", "Uid=sa;Pwd ;Database=shop timeout", one(Secret)},
	// The second pass takes the leftover "&pwd" for the value of the first field.
	{"password field empty, next one set", "login?password=&pwd=letmein fails", "login?password fails", map[Type]int{Secret: 2}},

	// passwords: after a colon
	{"password colon", "password: hunter2 rejected", "password rejected", one(Secret)},
	{"password colon Chinese", "密码：hunter2 登录失败", "密码 登录失败", one(Secret)},
	{"password colon glued to Chinese", "密码:hunter2，登录失败", "密码 登录失败", one(Secret)},
	{"password colon digits", "wifi密码：88481234 连不上", "wifi密码 连不上", one(Secret)},
	{"password colon symbol", "password: p@ssword! rejected", "password rejected", one(Secret)},
	{"password colon hyphen", "password: blue-cat7-hill rejected", "password rejected", one(Secret)},
	{"password json", `{"password":"letmein","user":"bob"} 401`, `{"password ,"user":"bob"} 401`, one(Secret)},
	{"password json phrase", `{"password": "open the door"} 401`, `{"password } 401`, one(Secret)},
	{"password escaped json", `{\"password\":\"letmein\"} 401`, `{\"password } 401`, one(Secret)},
	{"password yaml", `password: "letmein" rejected`, "password rejected", one(Secret)},
	{"password yaml phrase", `password: "open door7x now" rejected`, "password rejected", one(Secret)},
	{"password object", "{password:hunter2,user:bob} 401", "{password ,user:bob} 401", one(Secret)},

	{"password colon after 是", "密码是：hunter2 登录失败", "密码是 登录失败", one(Secret)},
	{"password colon after 为", "密码为:hunter2 登录失败", "密码为 登录失败", one(Secret)},
	{"pass assigned", "user=admin pass=letmein rejected", "user=admin pass rejected", one(Secret)},
	{"pass in a longer name", "DB_PASS=letmein rejected", "DB_PASS rejected", one(Secret)},
	{"pass in camel case", "dbPass = letmein rejected", "dbPass rejected", one(Secret)},
	{"pass ending a name", "SSHPASS=letmein dbpass=letmein rejected", "SSHPASS dbpass rejected", map[Type]int{Secret: 2}},
	{"pass with a number", "pass2=letmein rejected", "pass2 rejected", one(Secret)},

	// passwords: links
	{"password in a link", "postgres://admin:hunter2@10.0.0.5 timeout", "postgres:// timeout", map[Type]int{Secret: 1, PrivateIP: 1}},
	{"password in a link, escaped", "mysql://root:p%40ss@db.example.com/app", "mysql:// db.example.com/app", one(Secret)},
	{"password in a link, @", "mysql://root:p@ss@db.example.com/app", "mysql:// db.example.com/app", one(Secret)},
	{"password in a link, slash", "mysql://root:p/a@s@db.example.com/app down", "mysql:// /app down", one(Secret)},
	{"password in a link, no user", "redis://:letmein@cache:6379 refused", "redis:// cache:6379 refused", one(Secret)},
	{"password in a link, email as user", "smtp://me@example.com:letmein@mail.example.com refused", "smtp:// mail.example.com refused", one(Secret)},
	{"token in a link", "https://oauth2:" + "glpat-" + "a1B2c3D4e5F6g7H8i9J0@gitlab.com/a/b", "https:// gitlab.com/a/b", one(Secret)},

	{"password in a link, Chinese", "postgres://admin:密码hunter2密@10.0.0.5 timeout", "postgres:// timeout", map[Type]int{Secret: 1, PrivateIP: 1}},
	{"api key assigned", "api_key=letmein99 401", "api_key 401", one(Secret)},
	{"api key, camel case", `apiKey = "letmein" rejected`, "apiKey rejected", one(Secret)},
	{"api key, header style", "X-API-KEY=letmein rejected", "X-API-KEY rejected", one(Secret)},
	{"aws secret", "aws_secret_access_key=wJalrXUtnFEMI/K7MDENG denied", "aws_secret_access_key denied", one(Secret)},
	{"secret key", "SECRET_KEY=letmein django", "SECRET_KEY django", one(Secret)},
	{"private key", "private_key=letmein invalid", "private_key invalid", one(Secret)},
	{"client secret", "client_secret=letmein invalid_client", "client_secret invalid_client", one(Secret)},
	{"token in a URL", "https://example.com/cb?access_token=letmein&lang=en fails", "https://example.com/cb?access_token &lang=en fails", one(Secret)},
	{"blockchain key named like a setting", `EOS_PRIVATE_KEY=letmein cleos`, `EOS_PRIVATE_KEY cleos`, one(Secret)},
	{"api key after a word ending in eos", `videos_api_key=letmein MAX_API_KEY=letmein 401`, `videos_api_key MAX_API_KEY 401`, map[Type]int{Secret: 2}},
	{"token after a word ending in max", `climax_token=letmein 401`, `climax_token 401`, one(Secret)},
	{"password colon inside an assigned value", `api_key=abc,password: hunter2 fails`, `api_key ,password fails`, map[Type]int{Secret: 2}},
	{"password colon in a value, after a slash", "token=a1b2c3d4/password: hunter2 fails", "token /password fails", map[Type]int{Secret: 2}},
	{"password colon right after an assignment", `token = password: hunter2 fails`, `token fails`, map[Type]int{Secret: 2}},
	{"password colon after a quoted key", `secret="abc"password: hunter2 x`, `secret password x`, map[Type]int{Secret: 2}},
	{"user name like a password", `账号密码：zhang001 hunter2 登录失败`, `账号密码 登录失败`, one(Secret)},
	{"user name like a password, slash", `username/password: admin123 / Secret99x fails`, `username/password fails`, one(Secret)},
	{"token in a hash literal", `'token' => 'letmein' php`, `'token php`, one(Secret)},
	{"password goes on with a symbol", `password="abc"!def99 login`, `password login`, one(Secret)},
	{"password from adjacent strings", `password='abc'"def99" login`, `password login`, one(Secret)},
	{"password joined, wide spaces", `password="hunter"  +  "two99" java`, `password java`, one(Secret)},
	{"password longer count", `password: mysql1234 or`, `password or`, one(Secret)},
	{"password count, upper case", `password: MySQL123 rejected`, `password rejected`, one(Secret)},
	{"password count, underscore", `password: mysql_123 rejected`, `password rejected`, one(Secret)},
	{"mobile after a spelled-out tab", `\t13800138000 who`, `\t who`, one(Phone)},
	{"user label 账户密码", "账户密码：admin hunter2 失败", "账户密码 失败", one(Secret)},
	{"user label 帐号密码", "帐号密码：admin hunter2 失败", "帐号密码 失败", one(Secret)},
	{"user label 用户名和密码", "用户名和密码：admin hunter2 失败", "用户名和密码 失败", one(Secret)},
	{"user label login password", "login password：admin hunter2 失败", "login password 失败", one(Secret)},
	{"user label account password", "account password：admin hunter2 失败", "account password 失败", one(Secret)},
	{"user label email/password", "email/password：admin hunter2 失败", "email/password 失败", one(Secret)},
	{"password in a web link, number and #", "https://bob:2024#Secret@localhost/x down", "https:// /x down", one(Secret)},
	{"password after a user name", "账号密码：admin hunter2 登录失败", "账号密码 登录失败", one(Secret)},
	{"password after a user name, slash", "username/password: admin / hunter2 fails", "username/password fails", one(Secret)},
	{"password after a user name, bare field", "密码：root / Abc123456", "密码", one(Secret)},
	{"password product and 123", "mysql password: mysql123 access denied", "mysql password access denied", one(Secret)},
	{"password 123password", "password: 123password rejected", "password rejected", one(Secret)},
	{"password goes on after the quote", `password="abc"def99 login`, "password login", one(Secret)},
	{"password joined from two strings", `db.password="hunter"+"two99" java`, "db.password java", one(Secret)},
	{"us extension, word", "415-555-0123 extension 42 who", "who", one(Phone)},
	{"us extension, colon", "415-555-0123 ext: 42 who", "who", one(Phone)},
	{"mobile after a spelled-out newline", `\n13800138000 who`, `\n who`, one(Phone)},
	{"us after a spelled-out newline", `\n415-555-0123 who`, `\n who`, one(Phone)},
	{"hex key after a spelled-out newline", `\n` + hex64 + " who", `\n who`, one(HexSecret)},
	{"email in a URL, escaped", "https://x.com/?email=jane%40example.com fails", "https://x.com/?email= fails", one(Email)},
	{"key with hyphens", "gl" + "pat-aB3dE6gH9-kL2nP5rS8u rejected", "rejected", one(Secret)},
	{"sk key with hyphens", "sk" + "-aB3dE6gH9-kL2nP5rS8u rejected", "rejected", one(Secret)},
	{"password in a link, like a port", "mysql://root:1234/secret@db.example.com/app down", "mysql:// /app down", one(Secret)},
	{"password in a link, like a port and fragment", "mysql://root:2024#Secret@db.example.com/app down", "mysql:// /app down", one(Secret)},
	{"password in a link, like a port, no user", "redis://:12345/6@cache:6379 down", "redis:// down", one(Secret)},
	{"password in a link, email as user, slash", "smtp://me@example.com:let/mein@mail.example.com down", "smtp:// down", one(Secret)},
	{"password in a link, @ then slash", "redis://:p@ss/w@rd@cache:6379 down", "redis:// down", one(Secret)},
	{"password in a link, @ then question mark", "postgres://admin:S3cr@t?Pa55@db:5432 timeout", "postgres:// timeout", one(Secret)},
	{"password in a link, dotted user", "postgres://john.doe:1234/secret@db.example.com down", "postgres:// down", one(Secret)},
	{"password in a link, @ in the path", "https://bob:letmein@example.com/@alice down", "https:// example.com/@alice down", one(Secret)},
	{"password in a link, local, @ in the path", "https://bob:letmein@localhost/@alice down", "https:// localhost/@alice down", one(Secret)},
	{"passwords in two links", "http://a:letmein@b.com,http://c:letmein@d.com down", "http:// b.com,http:// d.com down", map[Type]int{Secret: 2}},
	{"email in a link with a port", "http://user-service:8080/api?email=bob@corp.example.com&x=1 fails", "http://user-service:8080/api?email= &x=1 fails", one(Email)},
	{"email after a link with a port", "http://db:8080，邮箱a@b.com 联系", "http://db:8080，邮箱 联系", one(Email)},
	{"email after a database link", "redis://cache:6379，邮箱a@b.com 联系", "redis://cache:6379，邮箱 联系", one(Email)},
	{"phone after a link", "mysql://root:p/ss@db，电话138 0013 8000", "mysql:// ，电话", map[Type]int{Secret: 1, Phone: 1}},
	{"card after a link", "mysql://root:p#ss@db，卡号4111 1111 1111 1111", "mysql:// ，卡号", map[Type]int{Secret: 1, BankCard: 1}},
	{"mnemonic after a link", "mysql://root:p/ss@db," + phrase12, "mysql:// ,", map[Type]int{Secret: 1, Mnemonic: 1}},
	{"password in curly quotes", "密码：“hunter2”登录失败", "密码 登录失败", one(Secret)},
	{"password in corner brackets", "密码是：「hunter2」登录失败", "密码是 登录失败", one(Secret)},
	{"password after an open curly quote", "密码：“hunter2 登录失败", "密码 登录失败", one(Secret)},
	{"password assigned in curly quotes", "password=“open door” rejected", "password rejected", one(Secret)},
	{"password joined in code", `"password=" + "letmein" in java`, `"password in java`, one(Secret)},
	{"password colon, user and password", "账号/密码：admin/admin123 登录失败", "账号/密码 登录失败", one(Secret)},
	{"password colon, comma", "password: hunter2,please help", "password help", one(Secret)},
	{"password colon, digits first", "密码：123abc 登录失败", "密码 登录失败", one(Secret)},
	{"password colon, underscore", "password: admin_123 rejected", "password rejected", one(Secret)},
	{"password colon, zeros", "password: 000000 rejected", "password rejected", one(Secret)},
	{"password colon, ampersand", "password: Tr0ub4dor&3 rejected", "password rejected", one(Secret)},
	{"password colon, four digits", "密码：1357 登录失败", "密码 登录失败", one(Secret)},
	{"password with Chinese inside", "password=p@ss中w0rd login", "password login", one(Secret)},
	{"password before a Chinese clause", "密码=letmein登录失败，错误500", "密码 登录失败，错误500", one(Secret)},
	{"password colon, partly an email", "password: P@ssw0rd.com1 err", "password err", one(Email)},
	{"password colon, shortest", "password: abc123 rejected", "password rejected", one(Secret)},

	// passwords: other rules see the whole value and count it once
	{"password is a key", "password=" + "sk-" + "a1b2c3d4e5f6a7b8c9d0 rejected", "password rejected", one(Secret)},
	{"password is a spaced card", "password=4111 1111 1111 1111 declined", "password declined", one(BankCard)},
	{"password is a mnemonic", "密码=" + phrase12 + " 恢复", "密码 恢复", one(Mnemonic)},
	{"password and key", "password=letmein " + "sk-" + "a1b2c3d4e5f6a7b8c9d0 rejected", "password rejected", map[Type]int{Secret: 2}},

	// US numbers without +1
	{"us parentheses", "(415) 555-0123 who called", "who called", one(Phone)},
	{"us parentheses, no space", "(415)555-0123 who called", "who called", one(Phone)},
	{"us parentheses, spaces", "(415) 555 0123 who called", "who called", one(Phone)},
	{"us hyphens", "415-555-0123 who called", "who called", one(Phone)},
	{"us dots", "415.555.0123 who called", "who called", one(Phone)},
	{"us leading 1", "1-415-555-0123 who called", "who called", one(Phone)},
	{"us leading 1, parentheses", "1 (415) 555-0123 who called", "who called", one(Phone)},
	{"us extension", "415-555-0123x42 who called", "who called", one(Phone)},
	{"us extension spelled out", "415-555-0123 ext. 42 who called", "who called", one(Phone)},
	{"us space then hyphen", "415 555-0123 who called", "who called", one(Phone)},
	{"us slash", "415/555-0123 who called", "who called", one(Phone)},
	{"us before x1080p", "415-555-0123 x1080p video", "x1080p video", one(Phone)},
	{"us before a bare ext", "415-555-0123ext who called", "ext who called", one(Phone)},
	{"us after a label", "tel:415-555-0123 who called", "tel: who called", one(Phone)},
	{"us inside Chinese", "号码415-555-0123是谁", "号码 是谁", one(Phone)},
	{"us toll-free", "800-555-0123 who called", "who called", one(Phone)},
	{"us lowest digits", "200-200-0000 who called", "who called", one(Phone)},
	{"us highest digits", "999-999-9999 who called", "who called", one(Phone)},

	// numbers next to each other; see also adjacent_test.go
	{"us number before a card", "(415) 555-2671 4111 1111 1111 1111 declined", "declined", map[Type]int{Phone: 1, BankCard: 1}},
	{"mobile before a private ip", "138 0013 8000 10.0.0.5:8080 down", "down", map[Type]int{Phone: 1, PrivateIP: 1}},
	{"ip with a prefix before a phone", "10.0.0.0/8 415-555-2671 who", "who", map[Type]int{Phone: 1, PrivateIP: 1}},
	{"two ips joined by a slash", "192.168.77.13/10.0.0.5 down", "/ down", map[Type]int{PrivateIP: 2}},
	{"card after a model and year", "Ford F-150 2023 4111 1111 1111 1111 declined", "Ford F-150 2023 declined", one(BankCard)},
	{"card after numbers like a mobile", "房间 135 1962 4111 1111 1111 1111", "房间 135 1962", one(BankCard)},
	{"card with 00 and a country code", "卡号 4111 1111 0044 1115 2026 年到期", "卡号 2026 年到期", one(BankCard)},
	{"card with 0086, hyphens", "卡号 4111-1111-0044-1115 2026", "卡号 2026", one(BankCard)},
	{"card containing a mobile", "卡号 6222 0212 1380 0138 008 开户行", "卡号 开户行", one(BankCard)},
	{"card after an ip and a colon", "x 10.0.0.5:4111 1111 1111 1111 y", "x : y", map[Type]int{PrivateIP: 1, BankCard: 1}},
	{"mobile after an ip and a full-width colon", "服务器192.168.1.5：138 0013 8000", "服务器 ：", map[Type]int{PrivateIP: 1, Phone: 1}},
	{"two ips joined by a colon", "192.168.77.13:10.0.0.5:8080 down", ": down", map[Type]int{PrivateIP: 2}},
	// two conflicts that need different readings in one query
	{"card after a phone, then a mobile after an ip", "(415) 555-2671 4111 1111 1111 1111 服务器192.168.1.5：138 0013 8000", "服务器 ：", map[Type]int{Phone: 2, BankCard: 1, PrivateIP: 1}},
	{"card after a year, then a card after a phone", "Ford F-150 2023 4111 1111 1111 1111 declined, call (415) 555-2671 4111 1111 1111 1111", "Ford F-150 2023 declined, call", map[Type]int{Phone: 1, BankCard: 2}},
	{"card after a phone, then a landline after an ip", "(415) 555-2671 4111 1111 1111 1111 and 10.0.0.5:010-62345678", "and :", map[Type]int{Phone: 2, BankCard: 1, PrivateIP: 1}},
	// what one reading leaves, the next pass removes
	{"mobiles, the second split 5-6", "x 138 0013 8000 13800 138000 y", "x y", map[Type]int{Phone: 2}},
	{"mobiles with 86-", "x 86-138-0013-8000 86-138-0013-8000 y", "x y", map[Type]int{Phone: 2}},
	{"mobile with 0044 inside", "x 139 0044 5678 15887 654321 y", "x y", map[Type]int{Phone: 2}},
	{"ip ranges", "RFC1918 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 ranges", "RFC1918 ranges", map[Type]int{PrivateIP: 3}},
	{"ip range before a year", "10.0.0.0/8 2026 aws vpc", "2026 aws vpc", one(PrivateIP)},
	{"ip range glued to a phone", "10.0.0.0/8-415-555-2671 x", "- x", map[Type]int{PrivateIP: 1, Phone: 1}},
	{"port then a phone", "x 10.0.0.5:8080.415-555-2671 y", "x . y", map[Type]int{PrivateIP: 1, Phone: 1}},
	{"port left before a mobile", "v1.2 10.0.0.5:8080 192.168.77.13 138 0013 8000 10.0.0.5:8080 x", "v1.2 :8080 x", map[Type]int{PrivateIP: 3, Phone: 1}},
	{"tie goes to the plain reading", "pay 2221 0054 3337 3576 2000 ok", "pay 2000 ok", one(BankCard)},
	{"fragments before digits", "x 135 1962 3782 822463 10005 5555 5555 5555 44444111 1111 1111 1111 y", "x 135 1962 y", map[Type]int{BankCard: 3}},
	{"two conflicts that both need the plain reading", "Ford F-150 2023 4111 1111 1111 1111, F-150 2023 5555 5555 5555 4444 declined", "Ford F-150 2023 , F-150 2023 declined", map[Type]int{BankCard: 2}},
	{"phones touching, after a password label", "密码:(021) 6234 5678+44 7911 123456 server", "密码: server", map[Type]int{Phone: 2}},
	{"phones touching, international", "password=+65 6123 4567+1 415 555 2671 y", "password y", map[Type]int{Phone: 2}},
	{"phones touching across a dot", "pwd: +44 20 7946 0958.+81 90-1234-5678 y", "pwd: . y", map[Type]int{Phone: 2}},
	{"landline touching a us number", "password: (415) 555-2671.(0571) 8765-4321 y", "password: . y", map[Type]int{Phone: 2}},
	{"date before a us number and a card", "x 2024-01-05 1 (415) 555-2671 4111 1111 1111 1111 y", "x 2024-01-05 y", map[Type]int{BankCard: 1, Phone: 1}},
	{"order number before a us number and a card", "订单 202412050001 1 (415) 555-2671 4111 1111 1111 1111 y", "订单 202412050001 y", map[Type]int{BankCard: 1, Phone: 1}},
	{"phone-like context the avoiding reading takes", "x 021 6234 0086 138 0013 8000 10.0.0.5:8080 y", "x 021 6234 y", map[Type]int{Phone: 1, PrivateIP: 1}},
	{"what the next pass removes counts", "x +65 6123 4567 021 6234 5555 5555 5555 4444 y", "x 4444 y", map[Type]int{BankCard: 1, Phone: 1}},
	{"what the next pass removes counts, hong kong", "x +852 9123 4567 158 2026 6222 0212 3456 7890 128 y", "x 7890 128 y", map[Type]int{BankCard: 1, Phone: 1}},
	{"what the next pass removes counts, landlines", "x 021 6234 0571 87654321 021-6234-5678 y", "x y", map[Type]int{BankCard: 1, Phone: 1}},
	{"password follows the chosen reading", "pwd: F-150 2023 4111 1111 1111 1111 y", "pwd: F-150 2023 y", one(BankCard)},
	{"ports left are not leaks", "A v1.2 10.0.0.5:8080 10.0.0.5:8080 010-62345678 13800138000 A", "A v1.2 :8080 A", map[Type]int{Phone: 2, PrivateIP: 2}},
	{"card with 00 and a country code before short numbers", "pay 3748-006408-40543 1952-353 ok", "pay 1952-353 ok", one(BankCard)},
	{"id numbers touching, after a password label", "密码：110105 19491231 002X.11010519491231002X 5G price", "密码： . 5G price", map[Type]int{IDNumber: 2}},
	{"ipv6 before a card", "x RTX 4090 fd00::1:5105 1051 0510 5100 y", "x RTX 4090 : y", map[Type]int{BankCard: 1, PrivateIP: 1}},
	{"us number cut by a card, after an ipv6", "x fd00::1-(415) 555-2671 4111 1111 1111 1111 4090 10.0.0.5.92  y", "x - 4090 10.0.0.5.92 y", map[Type]int{BankCard: 1, Phone: 1, PrivateIP: 1}},
	{"us number touching another", "x 415-555-2671 007-415-555-2671,  y", "x , y", map[Type]int{Phone: 2}},
	{"port then a hyphen and digits", "x 10.0.0.5:10.0.0.5:8080-007  y", "x : :8080-007 y", map[Type]int{PrivateIP: 2}},
	{"unicode spaces collapse", "a\u3000\u300010.0.0.5\u3000\u3000b", "a b", one(PrivateIP)},
	{"reported by 04", "weather a@example.com api_key=" + "sk-" + "a1b2c3d4e5f6a7b8c9d0 密码是：letmein9 13800138000 (415) 555-2671 4111 1111 1111 1111 192.168.77.13",
		"weather api_key 密码是", map[Type]int{Secret: 2, Email: 1, Phone: 2, BankCard: 1, PrivateIP: 1}},

	// combinations
	{"mixed", "a@b.com 13800138000 10.0.0.8 leak", "leak", map[Type]int{Email: 1, Phone: 1, PrivateIP: 1}},
	{"joined by a removal", "138 a@b.com 0013 8000 是谁", "是谁", map[Type]int{Email: 1, Phone: 1}},
	{"only a number left", "a@b.com 404", "", one(Email)},
	{"nothing left", "a@b.com, +6591234567!", "", map[Type]int{Email: 1, Phone: 1}},
}

// kept must come back byte for byte.
var kept = []testCase{
	{name: "plain", in: "latest stable Python release"},
	{name: "spacing untouched", in: "  two  spaces\tand tab "},
	{name: "full-width untouched", in: "ＡＢＣ　１２３"},
	{name: "empty", in: ""},
	{name: "invalid utf-8", in: "abc\xff\xfe def"},
	{name: "names", in: "张三 阿里巴巴 杭州 糖尿病"},
	{name: "evm address", in: "0xdAC17F958D2ee523a2206206994597C13D831ec7 token"},
	{name: "tron address", in: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"},
	{name: "bitcoin address", in: "bc1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5mdq"},
	{name: "git sha", in: "commit 23b9e86b5d1f4a0c9e8d7f6a5b4c3d2e1f0a9b8c"},
	{name: "uuid", in: "436d6515-e143-81ef-90e2-c3702c50a5d3"},
	{name: "phone digits inside a hash", in: "etag a13800138000b"},
	{name: "unix seconds", in: "1791936000 to date"},
	{name: "unix milliseconds", in: "1791936000000 to date"},
	{name: "decimal", in: "0.13800138000 eth and 13800138000.5"},
	{name: "dates", in: "2026-12-18 2026-12-25 schedule"},
	{name: "date range digits", in: "20261218 20261225"},
	{name: "time zones", in: "UTC+8 2026-12-18 10:00 to GMT +1 2026-12-18 10:00"},
	{name: "c++", in: "c++20 2024 2025 changes"},
	{name: "isbn", in: "ISBN 978-7-111-40701-0"},
	{name: "barcode", in: "0012345678905"},
	{name: "small number list", in: "41 11 11 11 11 11 11 11 sequence"},
	{name: "card failing luhn", in: "4111111111111112 order"},
	{name: "id failing check digit", in: "110105194912310021 order"},
	{name: "id with impossible month", in: "110105194913310025 order"},
	{name: "resolution", in: "3840x2160 120Hz 1920x1080"},
	{name: "service number", in: "95588 12306 400-820-8820"},
	{name: "public ip", in: "8.8.8.8 and 2001:4860:4860::8888"},
	{name: "loopback", in: "127.0.0.1:8080 connection refused"},
	{name: "metadata ip", in: "169.254.169.254 metadata"},
	{name: "172 outside private range", in: "172.32.0.1 whois"},
	{name: "version", in: "chrome 10.0.19045.4170 and 1.10.0.0.1"},
	{name: "times", in: "from 10:30:00 to 12:45:10"},
	{name: "mac address", in: "fd:12:34:56:78:9a vendor"},
	{name: "git remote", in: "git@github.com:0glabs/0g-router.git permission denied"},
	{name: "npm scope", in: "npm install @types/node@22.1.0"},
	{name: "handle", in: "@elonmusk tweets"},
	{name: "hyphenated name", in: "sk-learn-pipeline-example-tutorial"},
	{name: "word ending in sk", in: "task-management-2024-best-tools"},
	{name: "key prefix only", in: "what does sk-ant- or AKIA mean"},
	{name: "bearer question", in: "bearer authentication vs basic"},
	{name: "pem header question", in: "what does -----BEGIN RSA PRIVATE KEY----- mean in openssl"},
	{name: "public certificate", in: "-----BEGIN CERTIFICATE----- " + b64line},
	{name: "eleven mnemonic words", in: "legal winner thank year wave sausage worth useful legal winner thank"},
	{name: "digits only, nothing removed", in: "2026"},
	{name: "car models and years", in: "Ford F-150 2023 2024 vs BMW 135 2012-2013 comparison"},
	{name: "round numbers", in: "best 150 2000 3000 lumen, 15000 200000 price"},
	{name: "hong kong stock codes", in: "腾讯 00700 09988 03690 股价"},
	{name: "more stock codes", in: "00700 00941, 0056 00878 00919, 0388 2318 1299"},
	{name: "zero-padded codes", in: "error codes 0020 0030 0040"},
	{name: "gpu models", in: "RTX 4080 4090 5080 5090 and 4060 4070 5070 5090"},
	{name: "utc +7", in: "GMT +7 2024 2025 calendar, UTC +7 18-12-2026"},
	{name: "utc +7, eleven digits", in: "GMT +7 2024 2025 10 days"},
	{name: "+1 with too few digits", in: "score +1 2345 6789 points"},
	{name: "00 with too few digits", in: "codes 0066 2318 12"},
	{name: "plus inside a token", in: "page+44 2020 3030 index"},
	{name: "public ipv6 with a private-looking tail", in: "2001:fd12:3456::1 whois"},
	{name: "year ranges", in: "dynasty 1368-1644 276 years, 1990 2020 230 countries"},
	{name: "image scale", in: "logo@2x.png AppIcon@3x.jpg"},
	{name: "systemd units", in: "getty@tty1.service wg-quick@wg0.service"},
	{name: "isbn-10 and upc", in: "ISBN 0262033844 upc 041220576920 ean 0041220576920 4342735821755"},
	{name: "amount of 11 digits", in: "15000000000 won to usd"},
	{name: "utc +10", in: "UTC +10 2026-12-18 10:00"},
	{name: "signed number and years", in: "S&P +500 2024 2026"},
	{name: "names with a key prefix", in: "pypi-attestations-and-trusted-publishing-how-to-guide xoxb-your-token-here"},
	{name: "git at a private host", in: "git@example.com:org/repo and ssh://git@example.com/org/repo"},
	{name: "card digits inside a hash", in: "etag a4111111111111111b"},
	{name: "mnemonic words split by other text", in: "legal winner thank year wave sausage 或者 worth useful legal winner thank yellow"},
	{name: "signed amount", in: "revenue +200000000 users growth"},
	{name: "hyphenated names with digits", in: "sk-hynix-hbm4-mass-production-2026 pk-12-education-standards mk-677-ibutamoren-side-effects"},
	{name: "bearer tutorial", in: "bearer authentication-oauth2-tutorial"},
	{name: "git ssh", in: "ssh -T git@github.com and ssh://git@github.com/org/repo"},
	{name: "hex inside a longer token", in: "z" + hex64 + " " + hex64 + "z"},
	{name: "mnemonic words far apart", in: "legal winner thank year wave sausage ------------------ worth useful legal winner thank yellow"},
	{name: "key prefix inside a token", in: "xxghp_" + strings.Repeat("a1B2", 9)},
	{name: "63 hex digits", in: hex64[:63]},

	{name: "key fields after a colon", in: "token: unexpected end9 of input, api key: how2 rotate, secret: santa2026"},
	{name: "tokenizer settings", in: "pad_token=eos_token max_tokens=4096 eos_token = x"},
	{name: "key as a word", in: "primary key=id foreign_key=user_id keyboard=us"},
	{name: "comparison and arrow function", in: `if (token === undefined) return; if token == None: raise; then(token => console.log(token))`},
	{name: "comparison and arrow function, plain", in: "if token == expected fails, token => value"},
	{name: "model tokens", in: `image_token="<image>" stop_token="</s>" next_token = torch.argmax(x) bos_token=a unk_token=b sep_token=c cls_token=d mask_token=e`},
	{name: "token constants and calls", in: `use_auth_token=True token = null let token = localStorage.getItem('token') secret=<your-secret> token=[MASK]`},
	{name: "escaped link with a handle", in: `https://x.com/?u=https%3A%2F%2Fwww.tiktok.com%2F%40some.user%2Fvideo%2F123 downloader`},
	{name: "git, escaped", in: `git%40github.com:foo/bar.git clone`},
	{name: "names with capitals", in: `sk-SK-Chirp3-HD-Achernar sk-Hynix-HBM3E-16GB-datasheet xoxb-Slack-Bot-Token sk-SK-LukasNeural-voice`},
	{name: "web link with a hashbang", in: `http://localhost:4200#!/user@home angular`},
	{name: "password: standards with 123", in: `password: rfc1234 or password: iso1234`},
	{name: "no user label", in: `password: forgot iphone15pro`},
	{name: "title with two words after 密码", in: "密码：admin 默认是什么, password: reset / forgot"},
	{name: "web link with a hash path", in: "http://localhost:3000#/@alice"},
	{name: "user label and prose", in: "username and password: how windows11 login works"},
	{name: "password question", in: "how to reset password"},
	{name: "password title", in: "password: how to choose a strong one"},
	{name: "password title in Chinese", in: "密码：忘记了怎么办"},
	{name: "password plain word", in: "password: incorrect, password:required"},
	{name: "password quoted message", in: `password: "is not strong enough" error`},
	{name: "password lengths", in: "password: 8 characters, password: 12-character minimum, password: 128bit"},
	{name: "password year and round number", in: "password: 2026 guidelines, password: 10000 most common"},
	{name: "password three digits", in: "password: 123 meaning"},
	{name: "password terms", in: "password: sha256 or password: argon2id or password: SHA-512 on password: windows11"},
	{name: "password products and standards", in: "password: 1Password vs Bitwarden, password: RFC2898 derive, password: ISO27001, password: top100 list"},
	{name: "password names", in: "password: k8s-secret rotation, password: md5crypt vs bcrypt, password: R&D-team policy"},
	{name: "password title after 是", in: "密码是：什么意思"},
	{name: "pass as a word", in: "pass: hunter2 and boarding pass 2026"},
	{name: "pass inside a word", in: "bypass=true COMPASS=north lowpass=200"},
	{name: "password more terms", in: "password: utf8mb4 or password: ed25519 or password: x86_64 or password: 0x80070005 or password: 2FA-enabled"},
	{name: "password title in Chinese quotes", in: "密码：“忘记”怎么办，密码：【重要】通知"},
	{name: "password term with underscore", in: "password: aes_256 or password: varchar(255) or password: min:8|max:20"},
	{name: "links with a port variable or a tag", in: "http://localhost:${PORT}/@vite/client http://web:$PORT/@vite docker://registry:5000/img@v1 oci://ghcr:443/org/chart@v1"},
	{name: "password short token", in: "password: c#7 or v2.1"},
	{name: "password in code", in: "Password::min(8) and password: varchar(255)"},
	{name: "password then link", in: "password: https://example.com/reset2"},
	{name: "password not equal", in: "password != confirm"},
	{name: "password separator only", in: "what is password="},
	{name: "link with a port", in: "https://example.com:8080/path"},
	{name: "link with a port and a handle", in: "http://localhost:3000/@alice and http://[::1]:3000/@alice"},
	{name: "link with a user only", in: "ssh://git@example.com:22/org/repo"},
	{name: "link with a port before Chinese", in: "https://example.com:8080，关注@alice"},
	{name: "ten digits", in: "4155550123"},
	{name: "us number with spaces only", in: "250 300 2024 and 415 555 0123"},
	{name: "numbers in threes", in: "2024 2025 2026, 192.168.1, 2026-12-18, v1.22.333"},
	{name: "us area code from 0 or 1", in: "115-555-0123 015-555-0123 (115) 555-0123"},
	{name: "us exchange from 0 or 1", in: "415-155-0123 415.055.0123 (415) 155-0123"},
	{name: "range and year", in: "price 200-300 2026, 415-555 0123"},
	{name: "hong kong isbn", in: "ISBN 978-988-8028-46-2 and 978-711-1407-010"},
	{name: "us shape inside longer numbers", in: "part 12-415-555-0123, part 415-555-0123-99, part 415-555-01234, part a415-555-0123, part 415.555.0123.4"},
}

// TestVendorKeys has one key per prefix, so that losing a prefix is noticed.
func TestVendorKeys(t *testing.T) {
	const r = "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8s9T0" // 40
	for _, key := range []string{
		"sk" + "_live_" + r, "pk" + "_test_" + r, "rk" + "_live_" + r, "wh" + "sec_" + r,
		"gh" + "p_" + r, "gh" + "o_" + r, "github" + "_pat_" + r, "gl" + "pat-" + r,
		"AK" + "IA" + "ABCDEFGH12345678", "AS" + "IA" + "ABCDEFGH12345678",
		"AI" + "za" + r[:35], "ya" + "29." + r, "GOC" + "SPX-" + r,
		"xo" + "xb-" + r, "xa" + "pp-" + r, "h" + "f_" + r, "gs" + "k_" + r, "xa" + "i-" + r, "tv" + "ly-" + r,
		"np" + "m_" + r, "nt" + "n_" + r, "dop" + "_v1_" + hex64[:63], "S" + "G." + r + "." + r,
		"LT" + "AI" + r[:20], "AK" + "ID" + r[:32], "pp" + "lx-" + r, "nv" + "api-" + r, "s" + "k_" + hex64[:48],
		"lin" + "_api_" + r, "shp" + "at_" + hex64[:32], "ATA" + "TT3x" + r, "da" + "pi" + hex64[:32], "fi" + "gd_" + r,
		"sb" + "p_" + hex64[:40], "PM" + "AK-" + hex64[:24] + "-" + hex64[:34], "gl" + "rt-" + r, "f" + "w_" + r,
		"AGE-SECRET" + "-KEY-1" + strings.ToUpper(r) + strings.ToUpper(r[:18]),
		"r" + "8_" + r, "py" + "pi-" + r, "dc" + "kr_pat_" + r,
		"sk" + "-" + r, "pk" + "-partner-" + r, "mk" + "-" + r,
	} {
		checkCase(t, testCase{in: key + " rejected", want: "rejected", types: one(Secret)})
	}
}

// TestPhoneCountries has one number per capped country, each followed by a
// year or a small number that must survive, and samples of the other code ranges.
func TestPhoneCountries(t *testing.T) {
	for _, n := range []string{
		"+1 415 555 0123", "+7 912 345 67 89", "+31 6 1234 5678", "+33 6 12 34 56 78", "+34 612 345 678", "+44 7911 123456",
		"+49 151 2345 6789", "+55 11 91234 5678", "+60 11 2345 6789", "+61 412 345 678", "+63 912 345 6789", "+65 9123 4567",
		"+66 81 234 5678", "+81 90 1234 5678", "+82 10 1234 5678", "+84 91 234 5678", "+86 755 2345 6789", "+91 98765 43210",
		"+852 9123 4567", "+853 6612 3456", "+886 912 345 678", "+971 50 123 4567",
	} {
		checkCase(t, testCase{in: n + " 2026 scam", want: "2026 scam", types: one(Phone)})
		checkCase(t, testCase{in: n + " 24 scam", want: "24 scam", types: one(Phone)})
	}
	for _, n := range []string{
		"+20 100 123 4567", "+27 82 123 4567", "+30 691 234 5678", "+32 470 12 34 56", "+36 20 123 4567", "+41 79 123 45 67",
		"+51 912 345 678", "+58 412 123 4567", "+62 812 3456 7890", "+64 21 123 4567", "+90 532 123 4567", "+92 300 1234567",
		"+98 912 345 6789", "+212 612 345678", "+234 803 123 4567", "+254 712 345678", "+351 912 345 678", "+380 50 123 4567",
		"+420 601 123 456", "+502 5123 4567", "+593 99 123 4567", "+673 712 3456", "+855 12 345 678", "+880 1712 345678",
		"+966 50 123 4567", "+972 50 123 4567", "+998 90 123 4567", "+298 212345", "001 415 555 0123",
	} {
		checkCase(t, testCase{in: n + " scam", want: "scam", types: one(Phone)})
	}
}

func TestChinaNumbers(t *testing.T) {
	for _, p := range []string{"13", "14", "15", "16", "17", "18", "19"} {
		checkCase(t, testCase{in: p + "812345678 归属地", want: "归属地", types: one(Phone)})
	}
	for _, p := range []string{"10", "11", "12"} {
		in := p + "812345678 订单"
		checkCase(t, testCase{in: in, want: in})
	}
	for _, a := range []string{"010", "020", "021", "023", "025", "027", "028", "029", "0311", "0431", "0571", "0755", "0871", "0991"} {
		checkCase(t, testCase{in: a + "-62345678 是谁", want: "是谁", types: one(Phone)})
	}
	for _, l := range []string{"tel", "ph", "phone", "mobile", "mob", "cell", "number", "whatsapp", "wechat", "wx", "vx", "qq", "call"} {
		checkCase(t, testCase{in: l + "13812345678 是谁", want: l + " 是谁", types: one(Phone)})
	}
}

// TestCardShapes completes each prefix with its Luhn digit.
func TestCardShapes(t *testing.T) {
	for _, c := range []struct {
		prefix string
		n      int
	}{
		{"4", 16}, {"4", 19}, {"51", 16}, {"2221", 16}, {"2720", 16}, {"34", 15}, {"37", 15}, {"30", 14}, {"36", 14}, {"38", 14},
		{"35", 16}, {"62", 16}, {"62", 17}, {"62", 18}, {"62", 19}, {"95588", 19},
	} {
		body := c.prefix + "1234567890123456789"[:c.n-1-len(c.prefix)]
		hits := 0
		for d := range 10 {
			if got := Redact(body + string(rune('0'+d)) + " declined"); got.Query == "declined" && got.Redactions[0].Type == BankCard {
				hits++
			}
		}
		if hits != 1 {
			t.Errorf("prefix %s, %d digits: %d of 10 check digits accepted, want 1", c.prefix, c.n, hits)
		}
	}
}

func checkCase(t *testing.T, c testCase) {
	t.Helper()
	got := Redact(c.in)
	if got.Query != c.want {
		t.Errorf("Redact(%q).Query = %q, want %q", c.in, got.Query, c.want)
	}
	types := map[Type]int{}
	for _, r := range got.Redactions {
		types[r.Type] = r.Count
	}
	if len(c.types)+len(types) > 0 && !reflect.DeepEqual(types, c.types) {
		t.Errorf("Redact(%q) removed %v, want %v", c.in, types, c.types)
	}
}

func TestRemoved(t *testing.T) {
	for _, c := range removed {
		t.Run(c.name, func(t *testing.T) { checkCase(t, c) })
	}
}

func TestKept(t *testing.T) {
	for _, c := range kept {
		c.want = c.in
		t.Run(c.name, func(t *testing.T) { checkCase(t, c) })
	}
}

// TestManyConflicts checks that each conflict is decided on its own, and that
// those beyond maxConflicts keep the plain reading.
func TestManyConflicts(t *testing.T) {
	const item = "(415) 555-2671 4111 1111 1111 1111 "
	if got := Redact(strings.Repeat(item, 10) + "end"); got.Query != "end" {
		t.Errorf("Redact = %q", got.Query)
	}
	got := Redact(strings.Repeat(item, maxConflicts+3) + "end").Query
	if want := strings.Repeat("(415) 555- 1111 ", 3) + "end"; got != want {
		t.Errorf("Redact = %q, want %q", got, want)
	}
}

func TestRedactionsJSON(t *testing.T) {
	for in, want := range map[string]string{
		"hello":               `[]`,
		"10.0.0.1 a@b.com hi": `[{"type":"email","count":1},{"type":"private_ip","count":1}]`,
	} {
		got, err := json.Marshal(Redact(in).Redactions)
		if err != nil || string(got) != want {
			t.Errorf("Redact(%q).Redactions = %s, %v; want %s", in, got, err, want)
		}
	}
}

func TestWordlist(t *testing.T) {
	if len(bip39) != 2048 {
		t.Fatalf("wordlist has %d words, want 2048", len(bip39))
	}
}

// FuzzRedact checks what must hold for any input: a second
// run finds nothing new (not that the first missed nothing), an
// untouched query is unchanged, and valid text stays valid.
func FuzzRedact(f *testing.F) {
	for _, c := range append(append([]testCase{}, removed...), kept...) {
		f.Add(c.in)
	}
	f.Fuzz(func(t *testing.T, in string) {
		if utf8.RuneCountInString(in) > 400 {
			t.Skip("longer than the API allows")
		}
		got := Redact(in)
		if len(got.Redactions) == 0 && got.Query != in {
			t.Fatalf("nothing removed but %q became %q", in, got.Query)
		}
		if again := Redact(got.Query); len(again.Redactions) != 0 {
			t.Fatalf("Redact(%q) = %q still contains %v", in, got.Query, again.Redactions)
		}
		if utf8.ValidString(in) && !utf8.ValidString(got.Query) {
			t.Fatalf("Redact(%q) = %q is not valid UTF-8", in, got.Query)
		}
	})
}

func BenchmarkRedact(b *testing.B) {
	q := strings.Repeat("手机13800138000 a@b.com 4111 1111 1111 1111 ", 8)
	for range b.N {
		Redact(q)
	}
}
