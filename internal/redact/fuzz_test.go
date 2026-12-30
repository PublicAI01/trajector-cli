package redact_test

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/PublicAI01/trajector-cli/internal/envelope"
	"github.com/PublicAI01/trajector-cli/internal/redact"
)

type plantedCredential struct {
	text       string
	secret     string
	maskedInID bool
}

func plantedCredentials() []plantedCredential {
	supabase := supabaseSecretPrefix() + "fakefakefakefakefake"
	slack := slackToken("b", "0000000000-fakefakefake")
	return []plantedCredential{
		{text: supabase, secret: supabase, maskedInID: true},
		{text: shadowedAWSKeyID + " ", secret: shadowedAWSKeyID, maskedInID: true},
		{text: slack + " ", secret: slack, maskedInID: true},
		{text: " https://svc:fake-password@db.example.com/app ", secret: "fake-password", maskedInID: true},
		{text: " postgres://svc:fake/pass?word@db.example.com/app ", secret: "fake/pass?word", maskedInID: true},
		{text: " DB_PASSWORD=fake,pass;word ", secret: "fake,pass;word", maskedInID: true},
		{text: " token: api_key: fake0123fake4567 ", secret: "fake0123fake4567", maskedInID: true},
		{text: recognizedSecret, secret: recognizedSecret, maskedInID: true},
		{text: " dev.fake@company.org ", secret: "dev.fake@company.org"},
	}
}

func FuzzJSONLBytes_MasksAPlantedCredential(f *testing.F) {
	for i := range plantedCredentials() {
		f.Add(uint8(i), i%2 == 0, "deploy with ", "then restart")
	}
	f.Add(uint8(0), true, `{"note":"`, `","n":1}`)
	f.Add(uint8(1), false, `DB_PASSWORD="`, `" host=db`)
	f.Add(uint8(2), true, "line one\nline \\n two\t—", "\U0001f600 <b>&</b>")

	f.Fuzz(func(t *testing.T, kind uint8, escaped bool, before, after string) {
		credentials := plantedCredentials()
		planted := credentials[int(kind)%len(credentials)]
		before, after = strings.ToValidUTF8(before, "?"), strings.ToValidUTF8(after, "?")
		if strings.Contains(before+after, planted.secret) {
			t.Skip("the surrounding text already spells the credential")
		}
		value := before + planted.text + after
		token := jsonToken(t, value, escaped)
		password := jsonToken(t, "fake-pw "+value, escaped)

		documents := map[string]string{
			"object field":      `{"message":{"content":` + token + `},"n":1.50}`,
			"array element":     `{"message":{"content":[{"text":"ok"},` + token + `]}}`,
			"embedded document": `{"content":` + jsonToken(t, `{"stdout":`+token+`,"code":0}`, escaped) + `}`,
			"password field":    `{"db_password":` + password + `,"argv":["login",` + password + `]}`,
			"invalid byte":      `{"content":"` + "\xff" + token[1:] + `}`,
			"line of JSONL":     `{"type":"system"}` + "\n" + `{"content":` + token + "}\n",
		}
		if planted.maskedInID {
			documents["id field"] = `{"record_id":` + token + `,"cwd":` + token + `}`
		}
		for where, document := range documents {
			masked := redactedString(t, document)
			for line := range strings.Lines(masked) {
				if spells(t, line, planted.secret) {
					t.Errorf("%s: %q went out unmasked\n in  %q\n out %q", where, planted.secret, document, masked)
				}
			}
			if where == "password field" && masked != `{"db_password":"REDACTED","argv":["login","REDACTED"]}` {
				t.Errorf("password field: the whole value must go\n in  %q\n out %q", document, masked)
			}
		}

		text := "log " + strings.ReplaceAll(value, "\n", "\nlog ")
		if masked := redactedString(t, text); strings.Contains(masked, planted.secret) {
			t.Errorf("text that is not JSON: %q went out unmasked\n in  %q\n out %q", planted.secret, text, masked)
		}
	})
}

func FuzzJSONLBytes_KeepsTheDocumentAroundMaskedValues(f *testing.F) {
	for _, seed := range []string{
		"",
		"not json " + shadowedAWSKeyID,
		`{"id":"` + toolUseID + `","text":"` + recognizedSecret + `","n":1.50,"ok":true,"none":null}`,
		`[{"thinking":"","signature":"` + recognizedSecret + `"},["dev.fake@company.org",-0,1e2]]`,
		`{"thinkingSignature":"` + recognizedSecret + `","SIGNATURE" : "dev.fake@company.org"}`,
		`{"db":{"host":"h","user":"u","password":"hunter2hunter"},"argv":["hunter2hunter"]}`,
		`{"input":"{\"password\":\"hunter2hunter\",\"host\":\"h\",\"user\":\"u\"}","argv":["hunter2hunter"]}`,
		`{"a":"` + recognizedSecret + `","a":"x"}`,
		`{"session:token:` + fakeAlnum20 + `":"some text, long enough to lose its start"}`,
		`{"a":1,"a":2,"t":"token \u0041` + fakeAlnum20 + `"}`,
		`{"type":"image","source":{"type":"base64","data":"` + recognizedSecret + `"}}`,
		"{\"type\":\"user\"}\n\n{\"cut\":\"\n{\"text\":\"\\u0041KIA\"}\n",
		"{\n  \"k\\u0065y\": \"\\ud800\xff\"\n}",
	} {
		f.Add([]byte(seed))
	}

	f.Fuzz(func(t *testing.T, content []byte) {
		result, err := redact.MaskWithoutMemo(bytes.Clone(content))
		if err != nil {
			t.Fatal(err)
		}
		masked := string(result.Bytes())

		m := redact.NewMasker()
		for _, memo := range []string{"an empty", "a filled"} {
			again, err := m.JSONLBytes(bytes.Clone(content))
			if err != nil {
				t.Fatal(err)
			}
			if string(again.Bytes()) != masked {
				t.Errorf("masking with %s memo differs from masking without one\n in   %q\n with %q\n none %q", memo, content, again.Bytes(), masked)
			}
		}

		if document := string(bytes.TrimSpace(content)); json.Valid([]byte(document)) {
			assertDocumentKept(t, document, strings.TrimSpace(masked))
			return
		}
		assertLinesKept(t, string(content), masked)
	})
}

func FuzzSegment_KeepsSessionLinesAndStripsTheProjectPath(f *testing.F) {
	for _, seed := range []string{
		"",
		"{\"cwd\":\"/srv/work/project-alpha\"}",
		"\n",
		"{\"type\":\"user\",\"cwd\":\"/srv/work/project-alpha\",\"message\":{\"cwd\":\"/srv/other\"}}\n",
		"{\"c\\u0077d\":\"/srv/work\",\"type\":\"relocated\",\"relocatedCwd\":\"/srv/work/project-beta\"}\nnot json\n",
		" \t{\"cwd\" : \"/srv/work\"}\r\n\r{\"cwd\":\"/srv/work\"}\n",
		"{\"cwd\":\"/srv/a\",\"cwd\":\"/srv/b\"}\n",
		"{\"cwd\":[\"/srv/a\"],\"toolUseResult\":{\"type\":\"image\",\"file\":{\"base64\":\"" + recognizedSecret + "\"}}}\n",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, lines string) {
		result, err := redact.Segment(envelope.Segment{Lines: lines})
		if !strings.HasSuffix(lines, "\n") {
			if !errors.Is(err, redact.ErrIncompleteLine) {
				t.Fatalf("err = %v for a segment with a cut last line, want ErrIncompleteLine", err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		assertLinesKept(t, lines, result.Lines)

		masked := strings.Split(result.Lines, "\n")
		for i, line := range strings.Split(lines, "\n") {
			var before, after map[string]any
			if json.Unmarshal([]byte(line), &before) != nil || redact.HasDuplicateJSONKeys(line) {
				continue
			}
			if err := json.Unmarshal([]byte(masked[i]), &after); err != nil {
				t.Fatal(err)
			}
			if _, ok := before["cwd"].(string); ok && after["cwd"] != "[REDACTED_PATH]" {
				t.Errorf("cwd = %q, want the path token\n in  %q\n out %q", after["cwd"], line, masked[i])
			}
		}
	})
}

func assertLinesKept(t *testing.T, content, masked string) {
	t.Helper()
	before, after := strings.Split(content, "\n"), strings.Split(masked, "\n")
	if len(before) != len(after) {
		t.Fatalf("%d lines became %d\n in  %q\n out %q", len(before), len(after), content, masked)
	}
	for i := range before {
		if json.Valid([]byte(before[i])) {
			assertDocumentKept(t, before[i], after[i])
		}
	}
}

func assertDocumentKept(t *testing.T, document, masked string) {
	t.Helper()
	if redact.HasDuplicateJSONKeys(document) {
		return
	}
	if !json.Valid([]byte(masked)) {
		t.Fatalf("a JSON document came out as no JSON\n in  %q\n out %q", document, masked)
	}
	if before, after := unmaskable(t, document), unmaskable(t, masked); !slices.Equal(before, after) {
		t.Errorf("masking changed more than string values\n in  %q\n out %q", document, masked)
	}
}

func unmaskable(t *testing.T, document string) []string {
	t.Helper()
	dec := jsontext.NewDecoder(strings.NewReader(document), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	var kept []string
	signature := false
	for {
		container, read := dec.StackIndex(dec.StackDepth())
		isKey := container == '{' && read%2 == 0
		if dec.PeekKind() != '"' {
			tok, err := dec.ReadToken()
			if err != nil {
				return kept
			}
			kept = append(kept, tok.String())
			signature = false
			continue
		}
		raw, err := dec.ReadValue()
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case isKey:
			kept = append(kept, "key "+string(raw))
			var key string
			if err := json.Unmarshal(raw, &key); err != nil {
				t.Fatal(err)
			}
			signature = strings.HasSuffix(strings.ToLower(key), "signature")
			continue
		case signature:
			kept = append(kept, "signature "+string(raw))
		default:
			kept = append(kept, "string")
		}
		signature = false
	}
}

func jsonToken(t *testing.T, s string, escaped bool) string {
	t.Helper()
	if !escaped {
		token, err := jsontext.AppendQuote(nil, s)
		if err != nil {
			t.Fatal(err)
		}
		return string(token)
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, unit := range utf16.Encode([]rune(s)) {
		fmt.Fprintf(&b, `\u%04x`, unit)
	}
	b.WriteByte('"')
	return b.String()
}

func spells(t *testing.T, line, secret string) bool {
	t.Helper()
	var document any
	if err := json.Unmarshal([]byte(line), &document); err != nil {
		t.Fatalf("masked line is not JSON: %v: %q", err, line)
	}
	for _, s := range collectStrings(document, nil) {
		if strings.Contains(s, secret) {
			return true
		}
		var embedded any
		if json.Unmarshal([]byte(s), &embedded) == nil {
			for _, inner := range collectStrings(embedded, nil) {
				if strings.Contains(inner, secret) {
					return true
				}
			}
		}
	}
	return false
}
