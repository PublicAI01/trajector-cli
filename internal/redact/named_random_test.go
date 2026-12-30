package redact_test

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// maskedAs is text with every V standing for the secret, and the same text
// with the secret masked.
func maskedAs(secret string, texts ...string) []stringRedactionCase {
	var cases []stringRedactionCase
	for _, text := range texts {
		cases = append(cases, stringRedactionCase{
			name:  text,
			input: strings.ReplaceAll(text, "§", secret),
			want:  strings.ReplaceAll(text, "§", "REDACTED"),
		})
	}
	return cases
}

func kept(texts ...string) []stringRedactionCase {
	var cases []stringRedactionCase
	for _, text := range texts {
		cases = append(cases, stringRedactionCase{name: text + " is kept", input: text, want: text})
	}
	return cases
}

func TestAssignmentOperatorsOfOtherLanguagesNameASecret(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, append(maskedAs(fakeAlnum20,
		`apiKey := "§"`,
		"apiKey := `§`",
		`'password' => '§',`,
		`:api_key => "§"`,
		`$config["secret"] => "§"`,
	), kept(
		`apiKey := os.Getenv("API_KEY")`,
		`token := newToken2024x()`,
		`token => user.id`,
		`items.map(token => lookup2ndToken)`,
		`password := "changeme"`,
		`apiKey := "your-api-key-here"`,
	)...))
}

func TestTypedDeclarationNamesASecret(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, append(maskedAs(fakeAlnum20,
		`const apiKey: string = "§";`,
		`apiKey?: string = "§"`,
		`var apiKey string = "§"`,
		`char api_key[] = "§";`,
		`static const char api_key[64] = "§";`,
	), kept(
		`const apiKey: string = "";`,
		`token: string = "refresh"`,
		`<i v-model="form.authPassword" :disabled="form.connection2Method=='0'">`,
	)...))
}

func TestSecretBetweenEscapedQuotesIsRedacted(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, append(maskedAs(fakeAlnum20,
		`log {\"api_key\":\"§\",\"b\":1} end`,
		`log {\"api_key\": \"§\"} end`,
		`log {\\\"api_key\\\":\\\"§\\\"} end`,
		`log {\'token\': \'§\'} end`,
		`x API_KEY = \"§\"; y`,
		`const apiKey: string = \"§\";`,
		`apiKey := \"§\"`,
	), kept(
		`log {\"token\":\"refresh\"} end`,
		`{\"api_key\":\"$API_KEY\"} end`,
	)...))
}

func TestLineBreakSpelledOutEndsASecret(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, append(maskedAs(fakeAlnum20,
		`printf "API_KEY=§\nB=1"`,
		`printf "A=1\nSK=§\nB=1"`,
		`write("api_key: §\r\nB: 1")`,
		`API_KEY="§\n"`,
	), kept(
		`printf "TOKEN=refresh\nB=1"`,
		`match token=\d+\w+[a-z0-9]`,
	)...))
}

func TestAuthorizationHeaderIsRedacted(t *testing.T) {
	t.Parallel()
	basic := base64.StdEncoding.EncodeToString([]byte("svc:" + "hunter"))
	cases := append(maskedAs(fakeAlnum20,
		`Authorization: Bearer §`,
		`curl -H "Authorization: Bearer §" https://x.io`,
		`{'Authorization': 'Bearer §'} sent`,
		`log {\"authorization\":\"Bearer §\"} end`,
		`Bearer §`,
		`authorization: token §`,
		`Authorization: §`,
		`headers["Authorization"] = "§"`,
	), maskedAs(basic,
		`Authorization: Basic §`,
		`curl -H "Authorization: Basic §" https://x.io`,
		`Basic §`,
	)...)
	assertFieldRedactionCases(t, append(cases, kept(
		`Authorization: Bearer <token>`,
		`Authorization: Bearer $TOKEN`,
		`Authorization: Bearer ${API_TOKEN}`,
		`Authorization: Bearer YOUR_TOKEN_HERE`,
		`Authorization: Bearer ...`,
		`Authorization: required`,
		`a basic knowledge of base64`,
		`Basic security`,
		`the bearer authentication scheme`,
	)...))
}

func TestCookieHeaderIsRedacted(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, append(maskedAs(fakeAlnum20,
		`Cookie: sid=§`,
		`Cookie: theme=dark; sid=§; lang=en`,
		`curl -H 'cookie: a=1; sid=§' https://x.io`,
		`< set-cookie: sid=§; Path=/; Expires=Thu, 01 Jan 2026 00:00:00 GMT; HttpOnly`,
		`Cookie: a=§; b=§`,
	), kept(
		`Cookie: theme=dark`,
		`Cookie: _ga=GA1.2.1234567890.1700000000; lang=en-US`,
		`Set-Cookie: seen=1; Path=/; Domain=.x.io; Max-Age=31536000; SameSite=Lax`,
		`cookie = parse2ndCookie`,
	)...))
}

func TestAuthenticationHeaderHeldAsAJSONFieldIsRedacted(t *testing.T) {
	t.Parallel()
	basic := base64.StdEncoding.EncodeToString([]byte("svc:" + "hunter"))
	for _, tt := range []struct{ in, want string }{
		{`{"headers":{"Authorization":"Bearer §"}}`, `{"headers":{"Authorization":"Bearer REDACTED"}}`},
		{`{"headers":{"authorization":"token §"}}`, `{"headers":{"authorization":"token REDACTED"}}`},
		{`{"headers":{"Authorization":"§"}}`, `{"headers":{"Authorization":"REDACTED"}}`},
		{`{"headers":{"Cookie":"theme=dark; sid=§"}}`, `{"headers":{"Cookie":"theme=dark; sid=REDACTED"}}`},
		{`{"headers":{"Set-Cookie":"sid=§; Path=/"}}`, `{"headers":{"Set-Cookie":"sid=REDACTED; Path=/"}}`},
		{`{"headers":{"Authorization":"Basic ` + basic + `"}}`, `{"headers":{"Authorization":"Basic REDACTED"}}`},
		{`{"headers":{"Cookie":"theme=dark"}}`, `{"headers":{"Cookie":"theme=dark"}}`},
		{`{"note":"theme=dark; sid=§"}`, `{"note":"theme=dark; sid=§"}`},
	} {
		in, want := strings.ReplaceAll(tt.in, "§", fakeAlnum20), strings.ReplaceAll(tt.want, "§", fakeAlnum20)
		if got := redactedString(t, in); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestSecretArgumentOfACommandIsRedacted(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, append(maskedAs(fakeAlnum20,
		`gh auth login --token §`,
		`deploy --api-key '§' --region us`,
		`run "tool --client-secret §"`,
		`tool --password §`,
		`mysql -uroot -p§ app`,
		`mysql -h db -u root -p'§' app < dump.sql`,
		`docker exec db /usr/bin/mysqldump -u root -p§ app | gzip`,
		`mariadb -p§`,
	), kept(
		`tool --token $TOKEN`,
		`tool --token <token>`,
		`tool --token --verbose2show`,
		`tool --password`,
		`tool --max-tokens 4096abcd`,
		`run --ak max_turns=20 --ak config=configs/codex2toml.toml`,
		`mysql -u root -p app2023backup`,
		`mysql -uroot -p`,
		`mysql -uroot; ssh -p2222abcd host`,
		`tool -p`+fakeAlnum20,
	)...))
}

func TestSecretInATagIsRedacted(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, append(maskedAs(fakeAlnum20,
		`<password>§</password>`,
		`<ns:apiKey>§</ns:apiKey>`,
		`<string name="maps_api_key">§</string>`,
	), kept(
		`<password>${db.password}</password>`,
		`<token>refresh</token>`,
		`<title>`+fakeAlnum20+`</title>`,
	)...))
}

func TestSecretInATableCellIsRedacted(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, append(maskedAs(fakeAlnum20,
		`| api_key | § |`,
		"| `api_key` | `§` | prod |",
		"| **API key** | § |",
		"name | value\n api_token | §\n",
	), kept(
		`| token | required |`,
		`| password | varchar(255) |`,
		`| api_key | string | the key |`,
		`cat key | sha256sum`,
		`token || fallback2value`,
	)...))
}

func TestScanForNamedSecretsGrowsWithTheLengthOfTheText(t *testing.T) {
	if testing.Short() {
		t.Skip("scans values of up to 200 KB")
	}
	const count, growth = 1000, 8
	for name, unit := range map[string]string{
		"operators":         `token:=token=>`,
		"escaped quotes":    `token=\"token:\"`,
		"escaped ends":      `token=token=`,
		"types":             `token: a = "`,
		"flags":             `--token --token=`,
		"database clients":  `mysql -p mysql -pa`,
		"tags":              `<token><token>a`,
		"tables":            `|token|token`,
		"authorization":     `authorization:authorization: bearer `,
		"cookies":           `cookie:a=cookie:`,
		"signed addresses":  `&sig=a&x-amz-signature=`,
		"backslashes":       `\\\\token\\\\:\\\\`,
		"telegram prefixes": `1234567890:AA`,
	} {
		t.Run(name, func(t *testing.T) {
			fastest := func(n int) time.Duration {
				text := strings.Repeat(unit, n) + strings.Repeat("abcdefghij", n) + `\n`
				best := time.Duration(1<<63 - 1)
				for range 3 {
					began := time.Now()
					redactedField(t, text)
					best = min(best, time.Since(began))
				}
				return best
			}
			short, long := fastest(count), fastest(growth*count)
			t.Logf("%s, then %s for %d times the text", short, long, growth)
			if long > 3*growth*short {
				t.Errorf("%d times the text took %s against %s", growth, long, short)
			}
		})
	}
}

func TestRandomTokenJustAfterTheNameOfASecretIsRedacted(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, append(maskedAs(fakeAlnum20,
		`const key = process.env.API_KEY || "§"`,
		`api_key = os.getenv("API_KEY") or "§"`,
		`Authorization: ApiKey §`,
		`<a href="https://x.io/reset?token=§">link</a>`,
		`echo "TOKEN=§">>.env`,
		`API="${API_KEY:-§}/v1"`,
		`CMD ["x", "--api-key", "§"]`,
		`headers.set("Authorization", "§")`,
		`aws configure set aws_secret_access_key §`,
		`密钥：§`,
		`API_KEY_PROD=§`,
		`DB_PASS=§`,
	), kept(
		`const { tokens, spawnedBySessionId, liveTailDailyTokenCap } = read(keys, toolResultMessageIdPath)`,
		`--- PASS: TestMasker_Keeps9Of12HashesInGoSumLines (0.05s)`,
		`{"thinking":"","signature":"CAISq3ZtV8mWc2rNk5yBd7sHq3ZtV8mWc2rNk5yBd7s"}`,
		`feat(auth): sign in, see 3f2a9c1e8bd43f2a9c1e8bd43f2a9c1e8bd43f2a`,
		`  js-tokens@4.0.0: {integrity: sha512-Hq3ZtV8mWc2rNk5yBd7sHq3ZtV8mWc2rNk5yBd7s}`,
		`token 0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48`,
		`fix cookie: handle OAuth2Callback redirect`,
		`class="sk-fading-circle-container-wrapper"`,
		`git checkout sk-refactor-user-service-layer`,
		`the build used `+fakeAlnum20+` as its id`,
	)...))
}

func TestSecretNamedByItsNeighbourInAJSONDocumentIsRedacted(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		`{"name":"API_KEY","value":"§"}`,
		`{"token":{"value":"§"}}`,
		`{"args":["run","--token","§"]}`,
		`{"headers":{"Authorization":["§"]}}`,
	} {
		in = strings.ReplaceAll(in, "§", fakeAlnum20)
		if got := redactedString(t, in); strings.Contains(got, fakeAlnum20) {
			t.Errorf("%s went out as %s", in, got)
		}
	}
	for _, in := range []string{
		`{"name":"build","value":"§"}`,
		`{"args":["token","§"]}`,
	} {
		in = strings.ReplaceAll(in, "§", fakeAlnum20)
		if got := redactedString(t, in); got != in {
			t.Errorf("%s went out as %s", in, got)
		}
	}
}

func TestRandomTokenInAKeyLeavesTheValueAsItIs(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		`{"token §":"x"}`,
		`{"session:token:§":"some text, long enough to lose its start"}`,
		`{"token_id":"§","tokenId":"tok_§","authorizationIds":["§"]}`,
	} {
		in = strings.ReplaceAll(in, "§", fakeAlnum20)
		if got := redactedString(t, in); got != in {
			t.Errorf("%s went out as %s", in, got)
		}
	}
}

func TestRandomTokenInAKeyOfAnEmbeddedDocumentLeavesTheValueAsItIs(t *testing.T) {
	t.Parallel()
	in := strings.ReplaceAll(`{"content":"{\"session:token:§\":\"some text, long enough to lose its start\"}"}`, "§", fakeAlnum20)
	want := strings.ReplaceAll(in, fakeAlnum20, "REDACTED")
	if got := redactedString(t, in); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestVerdictOnAnArgumentStaysWithTheArguments(t *testing.T) {
	t.Parallel()
	in := strings.ReplaceAll(`{"a":["--token","§"],"c":"§"}`, "§", fakeAlnum20)
	want := `{"a":["--token","REDACTED"],"c":"` + fakeAlnum20 + `"}`
	if got := redactedString(t, in); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestEscapeBeforeARandomTokenStaysWhole(t *testing.T) {
	t.Parallel()
	in := strings.ReplaceAll(`{"a":1,"a":2,"t":"token \u0041§"}`, "§", fakeAlnum20)
	if got := redactedString(t, in); !json.Valid([]byte(got)) || strings.Contains(got, fakeAlnum20) {
		t.Errorf("%s went out as %s", in, got)
	}
}

func TestCookieIsRedactedHoweverADocumentHoldsIt(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		`{"cookies":[{"name":"session","value":"§","domain":".x.io"}]}`,
		`{"headers":[{"name":"Cookie","value":"theme=dark; session=§"}]}`,
		`{"headers":{"set-cookie":["theme=dark; Path=/","sid=§; Path=/"]}}`,
		`{"out":"curl got {\"Cookie\": \"session=§\"} back"}`,
		`{"out":"{'set-cookie': ['session=§; Path=/']}"}`,
		`{"out":"cookie: 'session=§'"}`,
	} {
		want := strings.ReplaceAll(in, "§", "REDACTED")
		in = strings.ReplaceAll(in, "§", fakeAlnum20)
		if got := redactedString(t, in); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestOneStringUnderTwoNamesIsRedactedTheSameWayEachTime(t *testing.T) {
	t.Parallel()
	in := strings.ReplaceAll(`{"a":{"name":"note","value":"id=§"},"b":{"name":"Cookie","value":"id=§"},"c":{"name":"Cookie","value":"id=§"}}`, "§", fakeAlnum20)
	want := strings.ReplaceAll(in, fakeAlnum20, "REDACTED")
	for range 20 {
		if got := redactedString(t, in); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
}

func TestRandomTokenASentenceNamesIsRedacted(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, append(maskedAs(fakeAlnum20,
		`the API key is: §`,
		`password is: §`,
		"token below:\n§",
		`API key is §`,
	), kept(
		`auth: request: `+fakeAlnum20,
		`"cookie": false, "build": "`+fakeAlnum20+`"`,
	)...))
}

func TestPrivateKeyInBase64IsRedacted(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("fakefakefake", 60)
	for _, label := range []string{"PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY", "OPENSSH PRIVATE KEY", "ENCRYPTED PRIVATE KEY"} {
		key := base64.StdEncoding.EncodeToString([]byte("-----BEGIN " + label + "-----\n" + body + "\n-----END " + label + "-----\n"))
		assertFieldRedactionCases(t, maskedAs(key,
			`    client-key-data: §`,
			`decoded from §`,
		))
		if got := redactedString(t, `{"client-key-data":"`+key+`"}`); got != `{"client-key-data":"REDACTED"}` {
			t.Errorf("%s in a field went out as %s", label, got)
		}
	}
	certificate := base64.StdEncoding.EncodeToString([]byte("-----BEGIN CERTIFICATE-----\n" + body + "\n-----END CERTIFICATE-----\n"))
	assertFieldRedactionCases(t, kept(`    certificate-authority-data: `+certificate))
}
