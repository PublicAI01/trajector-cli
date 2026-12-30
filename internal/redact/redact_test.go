package redact_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/PublicAI01/trajector-cli/internal/redact"
)

// recognizedSecret is a fake token whose format names it a secret
// wherever it stands, with no key or context beside it.
const recognizedSecret = "sbp" + "_fake7f91c2d8e4a6b3f05b21d8e64a90c07e3f9a"

var fakeOpenSSHPrivateKey = makeFakeOpenSSHPrivateKey(`b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW
QyNTUxOQAAACB7ZlJ8tkWCKdRJRGF1BngP3bkNbz8bMF6Yl5xLJp9m1QAAAJj2M3UO9jN1
DgAAAAtzc2gtZWQyNTUxOQAAACB7ZlJ8tkWCKdRJRGF1BngP3bkNbz8bMF6Yl5xLJp9m1QA
AAEAGZmFrZS1rZXktZm9yLXJlZGFjdGlvbi10ZXN0LW9ubHkBAgMEBQY=`)

func makeFakeOpenSSHPrivateKey(payload string) string {
	return strings.Join([]string{
		openSSHPrivateKeyMarker("BEGIN"),
		payload,
		openSSHPrivateKeyMarker("END"),
	}, "\n")
}

func openSSHPrivateKeyMarker(kind string) string {
	return "-----" + kind + " " + "OPEN" + "SSH" + " " + "PRIVATE" + " KEY-----"
}

// fakeAddress is an address no reserved domain covers, so the PII layer
// masks it wherever it reads it.
const fakeAddress = "dev.person@company.org"

// redactedString feeds raw text through JSONLBytes. Text that is not
// valid JSON takes the raw-line path, so this exercises the full
// layered scan the way a malformed session line would.
func redactedString(t testing.TB, s string) string {
	t.Helper()
	rb, err := redact.NewMasker().JSONLBytes([]byte(s))
	if err != nil {
		t.Fatalf("JSONLBytes: %v", err)
	}
	return string(rb.Bytes())
}

// redactedField wraps s as the "content" field of a JSON document, runs
// JSONLBytes, and returns the decoded value of "content" afterwards.
// This drives the production field-aware path end to end.
func redactedField(t testing.TB, s string) string {
	t.Helper()
	doc, err := json.Marshal(map[string]string{"content": s})
	if err != nil {
		t.Fatal(err)
	}
	rb, err := redact.NewMasker().JSONLBytes(doc)
	if err != nil {
		t.Fatalf("JSONLBytes: %v", err)
	}
	var out map[string]string
	if err := json.Unmarshal(rb.Bytes(), &out); err != nil {
		t.Fatalf("redacted output is not valid JSON: %v", err)
	}
	return out["content"]
}

type stringRedactionCase struct {
	name  string
	input string
	want  string
}

// assertFieldRedactionCases runs each case's input through the field-aware
// JSONL path via redactedField.
func assertFieldRedactionCases(t *testing.T, tests []stringRedactionCase) {
	t.Helper()
	assertRedactionCases(t, redactedField, tests)
}

// assertRawRedactionCases runs each case's input through the raw-line
// fall-back path via redactedString.
func assertRawRedactionCases(t *testing.T, tests []stringRedactionCase) {
	t.Helper()
	assertRedactionCases(t, redactedString, tests)
}

func assertRedactionCases(t *testing.T, fn func(testing.TB, string) string, tests []stringRedactionCase) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := fn(t, tt.input)
			if got != tt.want {
				t.Errorf("redacted %q = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestJSONLBytes_RawTextNoSecrets(t *testing.T) {
	input := []byte("hello world, this is normal text")
	result, err := redact.NewMasker().JSONLBytes(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(result.Bytes()) != string(input) {
		t.Errorf("expected unchanged input, got %q", result.Bytes())
	}
	// Should return the original slice when no changes
	if &result.Bytes()[0] != &input[0] {
		t.Error("expected same underlying slice when no redaction needed")
	}
}

func TestJSONLBytes_RawTextWithSecret(t *testing.T) {
	input := []byte("my key is " + recognizedSecret + " ok")
	result, err := redact.NewMasker().JSONLBytes(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	expected := []byte("my key is REDACTED ok")
	if !bytes.Equal(result.Bytes(), expected) {
		t.Errorf("got %q, want %q", result.Bytes(), expected)
	}
}

func TestJSONLBytes_NoSecrets(t *testing.T) {
	input := []byte(`{"type":"text","content":"hello"}`)
	result, err := redact.NewMasker().JSONLBytes(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(result.Bytes()) != string(input) {
		t.Errorf("expected unchanged input, got %q", result.Bytes())
	}
	if &result.Bytes()[0] != &input[0] {
		t.Error("expected same underlying slice when no redaction needed")
	}
}

func TestJSONLBytes_WithSecret(t *testing.T) {
	input := []byte(`{"type":"text","content":"key=` + recognizedSecret + `"}`)
	result, err := redact.NewMasker().JSONLBytes(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	expected := []byte(`{"type":"text","content":"key=REDACTED"}`)
	if !bytes.Equal(result.Bytes(), expected) {
		t.Errorf("got %q, want %q", result.Bytes(), expected)
	}
}

func TestRedactedBytes_Bytes(t *testing.T) {
	t.Parallel()
	input := []byte(`{"type":"text","content":"hello"}`)
	rb := redact.AlreadyRedacted(input)
	if !bytes.Equal(rb.Bytes(), input) {
		t.Errorf("Bytes() = %q, want %q", rb.Bytes(), input)
	}
}

func TestRedactedBytes_Len(t *testing.T) {
	t.Parallel()
	input := []byte(`some data`)
	rb := redact.AlreadyRedacted(input)
	if rb.Len() != len(input) {
		t.Errorf("Len() = %d, want %d", rb.Len(), len(input))
	}
}

func TestAlreadyRedacted(t *testing.T) {
	t.Parallel()
	input := []byte(`some data`)
	rb := redact.AlreadyRedacted(input)
	if !bytes.Equal(rb.Bytes(), input) {
		t.Errorf("AlreadyRedacted() = %q, want %q", rb.Bytes(), input)
	}
}

func TestJSONLBytes_TopLevelArray(t *testing.T) {
	// Top-level JSON arrays are valid JSONL and should be redacted.
	input := `["` + recognizedSecret + `","normal text"]`
	result := redactedString(t, input)
	expected := `["REDACTED","normal text"]`
	if result != expected {
		t.Errorf("got %q, want %q", result, expected)
	}
}

func TestJSONLBytes_TopLevelArrayNoSecrets(t *testing.T) {
	input := `["hello","world"]`
	result := redactedString(t, input)
	if result != input {
		t.Errorf("expected unchanged input, got %q", result)
	}
}

func TestJSONLBytes_MultipleObjects_AllRedacted(t *testing.T) {
	t.Parallel()
	// Regression test: JSONL with multiple top-level JSON objects must redact
	// secrets in ALL objects, not just the first. The single-JSON fast path must
	// not accidentally consume only the first object and return early.
	input := `{"content":"safe text","id":"abc"}
{"content":"key=` + recognizedSecret + `","id":"def"}
{"content":"also safe","id":"ghi"}`

	result := redactedString(t, input)

	// The secret in the second line should be redacted.
	if strings.Contains(result, recognizedSecret) {
		t.Error("secret in second JSONL object was not redacted")
	}
	if !strings.Contains(result, "REDACTED") {
		t.Error("expected REDACTED in output")
	}

	// IDs should be preserved (field-aware skip).
	for _, id := range []string{"abc", "def", "ghi"} {
		if !strings.Contains(result, id) {
			t.Errorf("ID %q should be preserved", id)
		}
	}

	// Non-secret content should be preserved.
	if !strings.Contains(result, "safe text") {
		t.Error("safe text in first object was corrupted")
	}
	if !strings.Contains(result, "also safe") {
		t.Error("safe text in third object was corrupted")
	}
}

func TestJSONLBytes_InvalidJSONLine(t *testing.T) {
	// Lines that aren't valid JSON should be processed with normal string redaction.
	input := `{"type":"text", "invalid ` + recognizedSecret + " json"
	result := redactedString(t, input)
	expected := `{"type":"text", "invalid REDACTED json`
	if result != expected {
		t.Errorf("got %q, want %q", result, expected)
	}
}

func TestJSONLBytes_FieldSkipPolicy(t *testing.T) {
	t.Parallel()
	// For each key, a document {"<key>":"<email address>"} is run through
	// JSONLBytes. Protected keys (signatures, IDs, paths) must keep the value
	// verbatim; every other key must have it masked.
	tests := []struct {
		key     string
		skipped bool
	}{
		// Fields ending in "id" should be skipped.
		{"id", true},
		{"session_id", true},
		{"sessionId", true},
		{"trace_id", true},
		{"traceID", true},
		{"userId", true},
		// Fields ending in "ids" should be skipped.
		{"ids", true},
		{"session_ids", true},
		{"userIds", true},
		// Signature fields should be skipped (any key ending in "signature").
		{"signature", true},
		{"thinkingSignature", true},
		{"thinking_signature", true},
		// Path-related fields should be skipped.
		{"filePath", true},
		{"file_path", true},
		{"cwd", true},
		{"root", true},
		{"directory", true},
		{"dir", true},
		{"path", true},
		// Fields that should NOT be skipped.
		{"content", false},
		{"type", false},
		{"name", false},
		{"text", false},
		{"output", false},
		{"input", false},
		{"command", false},
		{"args", false},
		{"video", false},      // ends in "o", not "id"
		{"identify", false},   // ends in "ify", not "id"
		{"signatures", false}, // does not end in "signature"
		{"signal_data", false},
		{"consideration", false}, // contains "id" but doesn't end with it
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			t.Parallel()
			doc, err := json.Marshal(map[string]string{tt.key: fakeAddress})
			if err != nil {
				t.Fatal(err)
			}
			rb, err := redact.NewMasker().JSONLBytes(doc)
			if err != nil {
				t.Fatalf("JSONLBytes: %v", err)
			}
			var out map[string]string
			if err := json.Unmarshal(rb.Bytes(), &out); err != nil {
				t.Fatalf("redacted output is not valid JSON: %v", err)
			}
			want := "[REDACTED_EMAIL]"
			if tt.skipped {
				want = fakeAddress
			}
			if out[tt.key] != want {
				t.Errorf("value of %q = %q, want %q", tt.key, out[tt.key], want)
			}
		})
	}
}

func TestJSONLBytes_SkippedFieldValueCollision(t *testing.T) {
	t.Parallel()
	input := `{"session_id":"` + fakeAddress + `","content":"` + fakeAddress + `"}`

	result := redactedString(t, input)

	if !strings.Contains(result, `"session_id":"`+fakeAddress+`"`) {
		t.Fatalf("expected skipped session_id to be preserved, got: %s", result)
	}
	if !strings.Contains(result, `"content":"[REDACTED_EMAIL]"`) {
		t.Fatalf("expected content field to be redacted, got: %s", result)
	}
}

func TestJSONLBytes_ArrayElementCollisionPreservesProtectedFields(t *testing.T) {
	t.Parallel()
	// An array element is collected without an owning key, so its replacement
	// applies to any string token with the same decoded value. When that value
	// collides with the value of a protected field (path, id, signature), the
	// protected field must stay byte-for-byte intact: observed values are never
	// rewritten. Only the array copy is masked.
	input := `{"file_path":"` + fakeAddress + `","cwd":"` + fakeAddress + `","thinkingSignature":"` + fakeAddress + `","session_id":"` + fakeAddress + `","attachments":["` + fakeAddress + `"]}`

	got := redactedString(t, input)
	for _, field := range []string{"file_path", "cwd", "thinkingSignature", "session_id"} {
		if !strings.Contains(got, `"`+field+`":"`+fakeAddress+`"`) {
			t.Errorf("protected field %q was rewritten: %s", field, got)
		}
	}
	if !strings.Contains(got, `"attachments":["[REDACTED_EMAIL]"]`) {
		t.Errorf("array copy of the address was not masked: %s", got)
	}
}

func TestJSONLBytes_ArrayUnderSkippedKeyPreserved(t *testing.T) {
	t.Parallel()
	// A container that is the value of a protected field is protected as a
	// whole: elements of an ids array keep their observed values even though
	// the same value is masked in an unprotected position.
	input := `{"session_ids":["` + fakeAddress + `"],"content":"` + fakeAddress + `"}`

	got := redactedString(t, input)
	if !strings.Contains(got, `"session_ids":["`+fakeAddress+`"]`) {
		t.Errorf("element of protected ids array was rewritten: %s", got)
	}
	if !strings.Contains(got, `"content":"[REDACTED_EMAIL]"`) {
		t.Errorf("content field was not masked: %s", got)
	}
}

func TestJSONLBytes_NestedArrayUnderProtectedKeyKeepsItsElements(t *testing.T) {
	t.Parallel()
	// The element protection reaches through nested arrays: they are still the
	// protected key's own value, not an object carrying field names of its own.
	got := redactedString(t, `{"session_ids":[["`+fakeAddress+`"]]}`)
	if !strings.Contains(got, `[["`+fakeAddress+`"]]`) {
		t.Errorf("element of a nested array under a protected key was rewritten: %s", got)
	}
}

func TestJSONLBytes_ObjectInsideProtectedArrayIsJudgedOnItsOwnKeys(t *testing.T) {
	t.Parallel()
	// A protected key covers its scalar value and the elements of an array it
	// owns — but an object is judged on its own field names wherever it sits,
	// as the key's direct value or inside that array. Until 2026-09-02 the
	// array frame folded the owning key's policy into the container policy,
	// which does reach into nested objects: every field of every object in an
	// array owned by a *signature key went out past every layer, and one
	// owned by an *id/*ids/path key past the PII layer.
	//
	// The direct-value document is asserted beside each nested one because it
	// is the behaviour the nested one has to match: the two must not disagree
	// about the same object.
	for _, key := range []string{"signature", "thinkingSignature", "record_ids", "trace_id", "file_path", "cwd"} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			nested := redactedString(t, `{"`+key+`":[{"pw":"`+recognizedSecret+`","contact":"`+fakeAddress+`"}]}`)
			if strings.Contains(nested, recognizedSecret) || strings.Contains(nested, fakeAddress) {
				t.Errorf("secret or address in an object inside an array owned by %q was left unmasked: %s", key, nested)
			}
			direct := redactedString(t, `{"`+key+`":{"pw":"`+recognizedSecret+`","contact":"`+fakeAddress+`"}}`)
			if strings.Contains(direct, recognizedSecret) || strings.Contains(direct, fakeAddress) {
				t.Errorf("secret or address in an object owned by %q was left unmasked: %s", key, direct)
			}
		})
	}
}

func TestJSONLBytes_ObjectKeyNeverReplaced(t *testing.T) {
	t.Parallel()
	// An object key spelled exactly like a replaced value must never be
	// rewritten: keys are structure, and masking one changes the document's
	// shape instead of hiding a secret.
	input := `{"items":["` + recognizedSecret + `"],"` + recognizedSecret + `":"safe"}`

	got := redactedString(t, input)
	if !strings.Contains(got, `"`+recognizedSecret+`":"safe"`) {
		t.Errorf("object key was rewritten: %s", got)
	}
	if !strings.Contains(got, `"items":["REDACTED"]`) {
		t.Errorf("array copy of the secret was not masked: %s", got)
	}
}

func TestJSONLBytes_PreservesThinkingSignature(t *testing.T) {
	t.Parallel()
	// Extended-thinking signatures are stored under keys like
	// "thinkingSignature". Rewriting a part of one that reads like a
	// secret corrupts the signature, which must be preserved verbatim.
	input := `{"type":"thinking","thinking":"plan","thinkingSignature":"` + recognizedSecret + `"}`

	result := redactedString(t, input)
	if !strings.Contains(result, `"thinkingSignature":"`+recognizedSecret+`"`) {
		t.Fatalf("expected thinkingSignature to be preserved verbatim, got: %s", result)
	}
}

// Each of these is named by a layer that recognizes its format. They are
// what a protected field must still mask.
var formatRecognizedCredentials = map[string]string{
	"supabase personal access token": "sbp_a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
	"credentialed postgres URI":      "postgres://svc:s3cr3t-p4ss@db.internal:5432/app",
	"semicolon connection string":    "Server=db.internal;User Id=svc;Password=s3cr3t;Encrypt=true",
	"credential assignment":          "DB_PASSWORD=s3cr3tp4ss",
}

func TestJSONLBytes_ProtectedFieldStillMasksFormatRecognizedCredentials(t *testing.T) {
	t.Parallel()
	// A field protected from the PII layer is not protected from the layers
	// that name a credential by its own format. Until 2026-08-31 the
	// protection was all-or-nothing, so a credential under any key ending in
	// "id" — aws_access_key_id, connection_id, an *_ids array — went out in
	// the clear past every layer.
	for _, key := range []string{"connection_id", "aws_access_key_id", "file_path", "cwd"} {
		for name, secret := range formatRecognizedCredentials {
			t.Run(key+"/"+name, func(t *testing.T) {
				t.Parallel()
				doc, err := json.Marshal(map[string]string{key: secret})
				if err != nil {
					t.Fatal(err)
				}
				rb, err := redact.NewMasker().JSONLBytes(doc)
				if err != nil {
					t.Fatalf("JSONLBytes: %v", err)
				}
				if strings.Contains(string(rb.Bytes()), secret) {
					t.Errorf("credential under protected key %q left unmasked: %s", key, rb.Bytes())
				}
			})
		}
	}
}

func TestJSONLBytes_ProtectedArrayStillMasksFormatRecognizedCredentials(t *testing.T) {
	t.Parallel()
	// The array a protected key owns inherits its policy, so it has to
	// inherit the masking half of it too.
	const secret = "sbp_a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	got := redactedString(t, `{"project_ids":["`+secret+`"]}`)
	if strings.Contains(got, secret) {
		t.Errorf("credential in a protected ids array left unmasked: %s", got)
	}
}

func TestJSONLBytes_ProtectedFieldKeepsObservedIdentities(t *testing.T) {
	t.Parallel()
	// The other half of the same policy, and the guard on the split above:
	// these fields carry observed facts, and if a secret layer's rule ever
	// starts matching an id or a signature the record is
	// corrupted with no way to recover it by reassembling later.
	observed := map[string]string{
		"id":          "msg_01XFDUDYJgAACzvnptvVoYEL",
		"tool_use_id": "toolu_01A09q90qw90lq917835lq9",
		"request_id":  "req_011CTgvBLJZfCFvnptvVoYEL",
		"user_id":     "user_63a1f2b8c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f_account__session_9f8e7d6c-5b4a-4321-8765-0f1e2d3c4b5a",
		"thinkingSignature": "EqQBCkYIBBgCIkAvBOsRhkAaRUmY7bIbHF9CqUp2oXnLmVePqvSwEuVGwTk3vjZ8xN1y" +
			"LpMcRdKfAhBnGiJlQwXsTvUuYoPaKdMbEgyq8vNcXbAdLmPqRfIaDNhYtGeWuVsKpLnCcSIwWmXjTgQvBnHrLcFdKpAy",
	}
	doc, err := json.Marshal(observed)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := redact.NewMasker().JSONLBytes(doc)
	if err != nil {
		t.Fatalf("JSONLBytes: %v", err)
	}
	var out map[string]string
	if err := json.Unmarshal(rb.Bytes(), &out); err != nil {
		t.Fatalf("redacted output is not valid JSON: %v", err)
	}
	for key, want := range observed {
		if out[key] != want {
			t.Errorf("observed value of %q was rewritten:\n  got  %q\n  want %q", key, out[key], want)
		}
	}
}

func TestPatternDetection(t *testing.T) {
	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "AWS access key",
			input: "key=AKIAYRWQG5EJLPZLBYNP",
			want:  "key=REDACTED",
		},
		{
			name:  "two AWS keys separated by space produce two REDACTED tokens",
			input: "key=AKIAYRWQG5EJLPZLBYNP AKIAYRWQG5EJLPZLBYNP",
			want:  "key=REDACTED REDACTED",
		},
		{
			name:  "adjacent AWS keys without separator merge into single REDACTED",
			input: "key=AKIAYRWQG5EJLPZLBYNPAKIAYRWQG5EJLPZLBYNP",
			want:  "key=REDACTED",
		},
	})
}

// supabaseSecretPrefix, supabasePersonalPrefix, and supabasePublishablePrefix
// assemble the Supabase credential prefixes from fragments so a complete token
// never appears verbatim in source. This mirrors openSSHPrivateKeyMarker above
// and keeps secret scanners (including GitHub push protection) from flagging
// synthetic test fixtures; the assembled runtime values exercise the redactor
// exactly as a real token would.
func supabaseSecretPrefix() string      { return "sb" + "_secret_" }
func supabasePersonalPrefix() string    { return "sb" + "p_" }
func supabasePublishablePrefix() string { return "sb" + "_publishable_" }

// TestSupabaseProviderTokens covers issue #1716: Supabase sb_secret_
// API keys and sbp_ personal access tokens captured in isolation.
// betterleaks coverage differs
// per prefix: its sb_secret_ rule is a composite rule that only fires when a
// *.supabase.co URL is co-present, so a bare sb_secret_ value never reaches
// its filter at all; its sbp_ rule fires standalone but requires an exact
// 40-character lowercase body, so bodies of another length (like the probe
// values below) never match its regex regardless of entropy. The deterministic
// provider-prefix layer must catch both regardless of entropy, body length, or
// the surrounding variable name.
func TestSupabaseProviderTokens(t *testing.T) {
	t.Parallel()

	secret := supabaseSecretPrefix() + "probe_20260710_7f91c2d8e4a6b3f0"
	realSecret := supabaseSecretPrefix() + "9uM4GhB0STF5R4K3HxQtlg_bzWW6DRj"
	sbpToken := supabasePersonalPrefix() + "test_probe_20260710_test_probe_2026071"
	// Real Supabase key bodies are base64url, which includes '-'. No other
	// fixture in this test contains a hyphen, so the charset's '-' member is
	// otherwise unpinned: narrowing [A-Za-z0-9_-] / [a-z0-9_-] to drop the
	// hyphen would still pass every other case here while silently truncating
	// (not merely shrinking) the match at the first hyphen in a real key,
	// leaking the remainder raw — the #1716 failure mode recurring via an
	// innocent charset "tidy-up".
	secretWithHyphen := supabaseSecretPrefix() + "probe-20260710-7f91c2d8e4a6b3f0"
	sbpTokenWithHyphen := supabasePersonalPrefix() + "probe-20260710-7f91c2d8e4a6b3f0"

	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "sb_secret_ standalone (issue #1716 repro value)",
			input: secret,
			want:  "REDACTED",
		},
		{
			name:  "sb_secret_ at start of line",
			input: secret + " is the service_role key",
			want:  "REDACTED is the service_role key",
		},
		{
			name:  "sb_secret_ at end of line",
			input: "service_role key: " + secret,
			want:  "service_role key: REDACTED",
		},
		{
			// Canonical .env form.
			name:  "sb_secret_ in env-style double-quoted assignment",
			input: `SUPABASE_SERVICE_ROLE_KEY="` + secret + `"`,
			want:  `SUPABASE_SERVICE_ROLE_KEY="REDACTED"`,
		},
		{
			name:  "sb_secret_ single-quoted value",
			input: "key: '" + secret + "'",
			want:  "key: 'REDACTED'",
		},
		{
			name:  "sb_secret_ multiple occurrences",
			input: secret + " then " + secret,
			want:  "REDACTED then REDACTED",
		},
		{
			name:  "sb_secret_ real-shaped mixed-case body",
			input: `SUPABASE_SERVICE_ROLE_KEY="` + realSecret + `"`,
			want:  `SUPABASE_SERVICE_ROLE_KEY="REDACTED"`,
		},
		{
			name:  "sbp_ personal access token (38-char body, betterleaks' rule requires exactly 40)",
			input: "SUPABASE_ACCESS_TOKEN=" + sbpToken,
			want:  "SUPABASE_ACCESS_TOKEN=REDACTED",
		},
		{
			name:  "sb_secret_ body with an early hyphen (real base64url shape)",
			input: secretWithHyphen,
			want:  "REDACTED",
		},
		{
			name:  "sbp_ body with an early hyphen (real base64url shape)",
			input: sbpTokenWithHyphen,
			want:  "REDACTED",
		},
	})
}

// TestSupabaseProviderTokenLengthBoundaries pins the {20,} body-length
// floor shared by both provider patterns as an explicit boundary rather than
// an emergent property of an unrelated fixture: a body of exactly 20 chars
// must redact, and a body of exactly 19 chars must be preserved. Before this
// test, the floor was pinned only accidentally — via key_rotation_handler
// (sb_secret_) happening to have a 20-char body, with no equivalent coverage
// for sbp_ at all. Each case fails if either pattern's minimum is tightened
// to {21,}.
func TestSupabaseProviderTokenLengthBoundaries(t *testing.T) {
	t.Parallel()

	const (
		body20 = "boundary_probe_2026x" // exactly 20 chars
		body19 = "boundary_probe_2026"  // exactly 19 chars
	)
	if len(body20) != 20 || len(body19) != 19 {
		t.Fatalf("fixture bodies are %d/%d chars, want 20/19", len(body20), len(body19))
	}

	secret20 := supabaseSecretPrefix() + body20
	secret19 := supabaseSecretPrefix() + body19
	sbp20 := supabasePersonalPrefix() + body20
	sbp19 := supabasePersonalPrefix() + body19

	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "sb_secret_ with exactly 20-char body redacts",
			input: secret20,
			want:  "REDACTED",
		},
		{
			name:  "sb_secret_ with exactly 19-char body is preserved",
			input: secret19,
			want:  secret19,
		},
		{
			name:  "sbp_ with exactly 20-char body redacts",
			input: sbp20,
			want:  "REDACTED",
		},
		{
			name:  "sbp_ with exactly 19-char body is preserved",
			input: sbp19,
			want:  sbp19,
		},
	})
}

// TestSupabaseProviderTokenOverRedactionGuards pins that the
// deterministic provider layer does not over-redact. Publishable keys are
// designed to be embedded in client code and are intentionally not targeted by
// this layer. A bare
// prefix or a prefix with a too-short body is not a credential.
func TestSupabaseProviderTokenOverRedactionGuards(t *testing.T) {
	t.Parallel()

	publishable := supabasePublishablePrefix() + "probe_20260710_7f91c2d8e4a6b3f0"
	shortSecret := supabaseSecretPrefix() + "short"
	shortToken := supabasePersonalPrefix() + "short"

	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "publishable key is not targeted by the provider layer",
			input: `NEXT_PUBLIC_SUPABASE_KEY="` + publishable + `"`,
			want:  `NEXT_PUBLIC_SUPABASE_KEY="` + publishable + `"`,
		},
		{
			name:  "sb_secret_ with too-short body is preserved",
			input: shortSecret,
			want:  shortSecret,
		},
		{
			name:  "sbp_ with too-short body is preserved",
			input: shortToken,
			want:  shortToken,
		},
		{
			name:  "bare sb_secret_ prefix in prose is preserved",
			input: "the " + supabaseSecretPrefix() + " prefix identifies Supabase secret keys",
			want:  "the " + supabaseSecretPrefix() + " prefix identifies Supabase secret keys",
		},
	})
}

// TestSupabaseProviderTokenLongIdentifierOverRedaction documents a
// known, accepted false-positive class: because the body charset includes
// underscore and the length check is {20,} with no upper bound, sufficiently
// long snake_case identifiers that merely start with a provider prefix are
// redacted even though they are not secrets — including mid-word, since the
// prefix is deliberately not anchored (see the package comment in
// providers.go). This is intentional: over-redaction is the safe direction,
// and reintroducing a \b anchor or a body-length cap to "fix" this would
// reopen the low-entropy under-redaction gap the provider layer exists to
// close. This test pins the tradeoff so it isn't silently reversed.
func TestSupabaseProviderTokenLongIdentifierOverRedaction(t *testing.T) {
	t.Parallel()

	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "long snake_case identifier starting with sb_secret_ is over-redacted",
			input: "func " + supabaseSecretPrefix() + "key_rotation_handler() {}",
			want:  "func REDACTED() {}",
		},
		{
			name:  "sbp_ mid-word inside a longer identifier is over-redacted",
			input: "call lib" + supabasePersonalPrefix() + "something_long_enough_value()",
			want:  "call libREDACTED()",
		},
	})
}

// TestJSONLBytes_SupabaseSecretRedacted drives the secret through the
// field-aware JSONL path, mirroring a Claude Code session line where
// the secret lives in a message-content leaf.
func TestJSONLBytes_SupabaseSecretRedacted(t *testing.T) {
	t.Parallel()
	secret := supabaseSecretPrefix() + "probe_20260710_7f91c2d8e4a6b3f0"
	line := `{"type":"user","message":{"role":"user","content":"the service_role key is ` + secret + ` now"}}`
	got := redactedString(t, line)
	if strings.Contains(got, secret) {
		t.Fatalf("secret survived JSONL redaction: %q", got)
	}
	if !strings.Contains(got, "REDACTED") {
		t.Fatalf("expected REDACTED placeholder in %q", got)
	}
}

// TestSupabaseProviderTokenBoundaries pins that the provider layer
// redacts a Supabase secret even when the prefix abuts a preceding *word*
// character. A \b anchor before the prefix only fires after a non-word
// character, so a secret glued to a preceding letter/digit/underscore — an
// underscore-joined name, or (in the JSONL raw-line fall-back path that scans
// undecoded text) a JSON escape whose trailing letter sits against the prefix,
// e.g. "…line1\nsb_secret_…" where the byte before "sb" is the literal 'n' —
// would slip past. These bodies are deliberately low-entropy, so no other
// layer backs the provider layer up: a miss reaches the blob raw. Each case
// fails if the leading \b anchor is reintroduced.
func TestSupabaseProviderTokenBoundaries(t *testing.T) {
	t.Parallel()

	secret := supabaseSecretPrefix() + "probe_20260710_7f91c2d8e4a6b3f0"
	sbpToken := supabasePersonalPrefix() + "test_probe_20260710_test_probe_2026071"

	assertRawRedactionCases(t, []stringRedactionCase{
		{
			name:  "sb_secret_ glued to a preceding word char",
			input: "x" + secret,
			want:  "xREDACTED",
		},
		{
			// Raw-text fall-back shape: the session line failed to parse as
			// JSON, so the scan runs on the undecoded bytes where "\n" is a
			// literal backslash-n and the 'n' abuts the prefix.
			name:  "sb_secret_ preceded by a literal JSON escape letter",
			input: `first line\n` + secret,
			want:  `first line\nREDACTED`,
		},
		{
			name:  "sbp_ preceded by a literal JSON escape letter",
			input: `first line\n` + sbpToken,
			want:  `first line\nREDACTED`,
		},
	})
}

// TestJSONLBytes_SupabaseSecretMalformedLineFallback drives the secret
// through the JSONL fall-back branch (the raw-line scan runs on lines where
// json.Unmarshal fails), with the secret glued to a literal "\n" escape so
// the byte before the prefix is a word char. This is the realistic path by
// which a malformed/truncated session line could leak a low-entropy
// Supabase secret; it must still be redacted.
func TestJSONLBytes_SupabaseSecretMalformedLineFallback(t *testing.T) {
	t.Parallel()
	secret := supabaseSecretPrefix() + "probe_20260710_7f91c2d8e4a6b3f0"
	// Trailing garbage after the closing brace makes json.Unmarshal fail, forcing
	// the raw-line fall-back; inside, "\n" is a literal backslash-n before "sb".
	line := `{"content":"line1\n` + secret + `"} <-- truncated`
	got := redactedString(t, line)
	if strings.Contains(got, secret) {
		t.Fatalf("secret survived JSONL fall-back redaction: %q", got)
	}
	if !strings.Contains(got, "REDACTED") {
		t.Fatalf("expected REDACTED placeholder in %q", got)
	}
}

func TestCredentialedURIs(t *testing.T) {
	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "postgres URI",
			input: "DATABASE_URL=postgres://app:pwd123@db.example.com:5432/app",
			want:  "DATABASE_URL=REDACTED",
		},
		{
			name:  "postgresql URI with query",
			input: `dsn="postgresql://svc:moderatepw@localhost/app?sslmode=require"`,
			want:  `dsn="REDACTED"`,
		},
		{
			name:  "mongodb srv URI",
			input: "mongo=mongodb+srv://user:pass123@cluster0.example.mongodb.net/app?retryWrites=true",
			want:  "mongo=REDACTED",
		},
		{
			name:  "mysql URI",
			input: "mysql://root:p@localhost:3306/app",
			want:  "REDACTED",
		},
		{
			name:  "redis URI with empty username",
			input: "cache redis://:hunter2@localhost:6379/0",
			want:  "cache REDACTED",
		},
		{
			name:  "generic credentialed URL",
			input: "proxy=https://user:pass@example.com/path",
			want:  "proxy=REDACTED",
		},
		{
			name:  "URL without password is preserved",
			input: "repo=ssh://git@localhost/PublicAI01/trajector-cli",
			want:  "repo=ssh://git@localhost/PublicAI01/trajector-cli",
		},
		{
			name:  "colon and at-sign in path are preserved",
			input: "url=https://example.com/a:b@c",
			want:  "url=https://example.com/a:b@c",
		},
	})
}

func TestDatabaseConnectionStringRedaction(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "postgres keyword DSN",
			input: `dsn="host=db.example.com port=5432 user=svc password=secret dbname=app sslmode=require"`,
			want:  `dsn="REDACTED"`,
		},
		{
			name:  "postgres keyword DSN different order",
			input: "password=secret sslmode=require user=svc host=db.example.com dbname=app",
			want:  "REDACTED",
		},
		{
			name:  "sql server connection string",
			input: "conn=Server=tcp:db.example.com,1433;Database=app;User Id=svc;Password=secret;Encrypt=true",
			want:  "conn=REDACTED",
		},
		{
			name:  "odbc connection string",
			input: "conn=Driver={ODBC Driver 18 for SQL Server};Server=db;UID=svc;PWD=secret;Database=app",
			want:  "conn=REDACTED",
		},
		{
			name:  "jdbc query password",
			input: "jdbc:postgresql://db.example.com:5432/app?user=svc&password=secret&ssl=true",
			want:  "REDACTED",
		},
		{
			name:  "postgres URL query password without userinfo",
			input: "DATABASE_URL=postgresql://db.example.com:5432/app?user=svc&password=secret&sslmode=require",
			want:  "DATABASE_URL=REDACTED",
		},
		{
			name:  "postgres URL query password is case-insensitive",
			input: "DATABASE_URL=postgresql://db.example.com:5432/app?user=svc&Password=secret&sslmode=require",
			want:  "DATABASE_URL=REDACTED",
		},
		{
			name:  "mongodb URL query password without userinfo",
			input: "MONGO_URL=mongodb://cluster0.example.mongodb.net/app?authSource=admin&username=svc&password=secret",
			want:  "MONGO_URL=REDACTED",
		},
		{
			name:  "mongodb srv URL query password without userinfo",
			input: "MONGO_URL=mongodb+srv://cluster0.example.mongodb.net/app?authSource=admin&username=svc&password=secret",
			want:  "MONGO_URL=REDACTED",
		},
		{
			name:  "placeholder password in database URL query is preserved",
			input: "DATABASE_URL=postgresql://db.example.com/app?user=svc&password=${DB_PASSWORD}",
			want:  "DATABASE_URL=postgresql://db.example.com/app?user=svc&password=${DB_PASSWORD}",
		},
		{
			name:  "jdbc semicolon password",
			input: "jdbc:sqlserver://db.example.com:1433;databaseName=app;user=svc;password=secret;encrypt=true",
			want:  "REDACTED",
		},
		{
			name:  "ado.net quoted password with embedded semicolons",
			input: `conn=Server=db.example.com;User ID=svc;Password="se;cret;here";Encrypt=true`,
			want:  "conn=REDACTED",
		},
		{
			name:  "ado.net single-quoted password with embedded semicolons",
			input: `conn=Server=db.example.com;User ID=svc;Password='se;cret;here';Encrypt=true`,
			want:  "conn=REDACTED",
		},
	})
}

func TestBoundedCredentialValueRedaction(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "db password env var",
			input: "DB_PASSWORD=secret123",
			want:  "DB_PASSWORD=REDACTED",
		},
		// `,` `;` and `&` are legal password bytes. Until 2026-09-13 the
		// value pattern treated each of them as the end of the value, so
		// only the head of the password was masked and the tail went out
		// in the clear — the "masked, but not all of it" failure, which is
		// worse than no rule at all because the record then reads as
		// redacted.
		{
			name:  "comma inside the password",
			input: "DB_PASSWORD=Xk7q,mQ2vR",
			want:  "DB_PASSWORD=REDACTED",
		},
		{
			name:  "semicolon inside the password",
			input: "MYSQL_PASSWORD=Xk7q;mQ2vR",
			want:  "MYSQL_PASSWORD=REDACTED",
		},
		{
			name:  "ampersand inside the password",
			input: "PGPASSWORD=Xk7q&mQ2vR",
			want:  "PGPASSWORD=REDACTED",
		},
		// A separator followed by another assignment really is a
		// separator, and what follows it is not the user's password.
		{
			name:  "query string separator still ends the value",
			input: "db_password=secret123&retries=3",
			want:  "db_password=REDACTED&retries=3",
		},
		{
			name:  "postgres password env var",
			input: "PGPASSWORD='secret123'",
			want:  "PGPASSWORD='REDACTED'",
		},
		{
			name:  "redis password env var",
			input: `REDIS_PASSWORD="secret123"`,
			want:  `REDIS_PASSWORD="REDACTED"`,
		},
		{
			name:  "lowercase database password",
			input: "database_password=secret123",
			want:  "database_password=REDACTED",
		},
		{
			name:  "prefixed db password env var",
			input: "APP_DB_PASSWORD=secret123",
			want:  "APP_DB_PASSWORD=REDACTED",
		},
		{
			name:  "prefixed mysql password env var",
			input: "PROD_MYSQL_PWD=secret123",
			want:  "PROD_MYSQL_PWD=REDACTED",
		},
		{
			name:  "mysql root password env var",
			input: "MYSQL_ROOT_PASSWORD=secret123",
			want:  "MYSQL_ROOT_PASSWORD=REDACTED",
		},
		{
			name:  "mariadb root password env var",
			input: "MARIADB_ROOT_PASSWORD=secret123",
			want:  "MARIADB_ROOT_PASSWORD=REDACTED",
		},
		{
			name:  "mongo initdb root password env var",
			input: "MONGO_INITDB_ROOT_PASSWORD=secret123",
			want:  "MONGO_INITDB_ROOT_PASSWORD=REDACTED",
		},
		{
			name:  "mssql sa password env var",
			input: "MSSQL_SA_PASSWORD=secret123",
			want:  "MSSQL_SA_PASSWORD=REDACTED",
		},
		{
			name:  "double underscore separator",
			input: "DB__PASSWORD=secret123",
			want:  "DB__PASSWORD=REDACTED",
		},
	})
}

func TestBoundedCredentialValueOverRedactionGuards(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "placeholder env var is preserved",
			input: "DB_PASSWORD=${DB_PASSWORD}",
			want:  "DB_PASSWORD=${DB_PASSWORD}",
		},
		{
			name:  "already redacted value is preserved",
			input: "DB_PASSWORD=REDACTED",
			want:  "DB_PASSWORD=REDACTED",
		},
		{
			name:  "prose about password is preserved",
			input: "the password field should be rotated regularly",
			want:  "the password field should be rotated regularly",
		},
		{
			name:  "generic key is preserved",
			input: "key=not-a-secret-setting",
			want:  "key=not-a-secret-setting",
		},
		{
			name:  "shell pwd is preserved",
			input: "PWD=/workspace/project",
			want:  "PWD=/workspace/project",
		},
		{
			name:  "standalone password assignment is preserved",
			input: "password=not-a-secret-setting",
			want:  "password=not-a-secret-setting",
		},
		{
			name:  "password reset query parameter is preserved",
			input: "https://example.com/?password_reset=true",
			want:  "https://example.com/?password_reset=true",
		},
		{
			name:  "generic https password query is preserved",
			input: "https://example.com/callback?user=svc&password=not-a-db-credential&debug=true",
			want:  "https://example.com/callback?user=svc&password=not-a-db-credential&debug=true",
		},
		{
			name:  "db password hash field is preserved",
			input: "DB_PASSWORD_HASH=abcdef",
			want:  "DB_PASSWORD_HASH=abcdef",
		},
		{
			name:  "non-credential mysql field is preserved",
			input: "MYSQL_USER_ID=alice",
			want:  "MYSQL_USER_ID=alice",
		},
		{
			name:  "angle bracket placeholder is preserved",
			input: "DB_PASSWORD=<password>",
			want:  "DB_PASSWORD=<password>",
		},
		{
			name:  "your_password placeholder is preserved",
			input: "DB_PASSWORD=your_password",
			want:  "DB_PASSWORD=your_password",
		},
		{
			name:  "your-db-password placeholder is preserved",
			input: "DB_PASSWORD=<your-db-password>",
			want:  "DB_PASSWORD=<your-db-password>",
		},
		{
			name:  "asterisk mask placeholder is preserved",
			input: "DB_PASSWORD=*****",
			want:  "DB_PASSWORD=*****",
		},
		{
			name:  "dot mask placeholder is preserved",
			input: "DB_PASSWORD=......",
			want:  "DB_PASSWORD=......",
		},
		{
			name:  "secret_here placeholder is preserved",
			input: "DB_PASSWORD=secret_here",
			want:  "DB_PASSWORD=secret_here",
		},
		{
			name:  "placeholder literal is preserved",
			input: "DB_PASSWORD=placeholder",
			want:  "DB_PASSWORD=placeholder",
		},
	})
}

func TestPasswordWithCredentialContextIsRedacted(t *testing.T) {
	t.Parallel()
	password := "hunter" + "42deploy"
	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "password passed to a login call is redacted",
			input: `login("deploy", "` + password + `")`,
			want:  `login("deploy", "REDACTED")`,
		},
		{
			name:  "password beside a host and a user is redacted",
			input: "host: 10.20.30.40:5432\nuser: deploy\npassword: " + password,
			want:  "host: 10.20.30.40:5432\nuser: deploy\npassword: REDACTED",
		},
	})
}

func TestPasswordShownMaskedOrCutShortIsRedactedUnderADatabaseKeyOrInAConnectionString(t *testing.T) {
	t.Parallel()
	cutShort := "hun" + "..." + "ter2"
	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "database password key with a value cut short",
			input: "DB_PASSWORD=" + cutShort,
			want:  "DB_PASSWORD=REDACTED",
		},
		{
			name:  "database password key with a value shown masked",
			input: "DB_PASSWORD=pa**ss***word",
			want:  "DB_PASSWORD=REDACTED",
		},
		{
			name:  "keyword connection string",
			input: "host=db user=u password=" + cutShort + " dbname=x",
			want:  "REDACTED",
		},
		{
			name:  "semicolon connection string",
			input: "Server=db;User Id=u;Password=" + cutShort + ";",
			want:  "REDACTED;",
		},
	})
	assertRawRedactionCases(t, []stringRedactionCase{
		{
			name:  "password key beside host and user keys",
			input: `{"host":"db","user":"u","password":"` + cutShort + `"}`,
			want:  `{"host":"db","user":"u","password":"REDACTED"}`,
		},
		{
			name:  "database password key",
			input: `{"db_password":"` + cutShort + `"}`,
			want:  `{"db_password":"REDACTED"}`,
		},
	})
}

// Pins that single-char "masks" and arbitrary <…> wrappers do NOT count as
// placeholders, so credentials that happen to be short or bracket-wrapped
// still get redacted. The opposite cases (`***`, `<password>`, etc.) are
// covered above in TestBoundedCredentialValueOverRedactionGuards.
func TestShortAndOpaquePlaceholdersFallThrough(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "single x is not a mask",
			input: "DB_PASSWORD=x",
			want:  "DB_PASSWORD=REDACTED",
		},
		{
			name:  "single dash is not a mask",
			input: "DB_PASSWORD=-",
			want:  "DB_PASSWORD=REDACTED",
		},
		{
			name:  "single asterisk is not a mask",
			input: "DB_PASSWORD=*",
			want:  "DB_PASSWORD=REDACTED",
		},
		{
			name:  "two-char repeat is not a mask",
			input: "DB_PASSWORD=xx",
			want:  "DB_PASSWORD=REDACTED",
		},
		{
			name:  "bracketed value with digits is not a placeholder",
			input: "DB_PASSWORD=<hunter2>",
			want:  "DB_PASSWORD=REDACTED",
		},
		{
			name:  "bracketed mixed-case value is not a placeholder",
			input: "DB_PASSWORD=<RealPassword>",
			want:  "DB_PASSWORD=REDACTED",
		},
	})
}

func TestOpenSSHPrivateKeyBlock(t *testing.T) {
	input := "key:\n" + fakeOpenSSHPrivateKey + "\nend"
	want := "key:\nREDACTED\nend"

	got := redactedField(t, input)
	if got != want {
		t.Errorf("redacted private key block = %q, want %q", got, want)
	}
	if strings.Contains(got, openSSHPrivateKeyMarker("BEGIN")) || strings.Contains(got, openSSHPrivateKeyMarker("END")) {
		t.Errorf("private key block markers should be fully redacted, got %q", got)
	}
}

func TestJSONLBytes_CredentialedURI(t *testing.T) {
	input := `{"type":"text","content":"DATABASE_URL=postgres://app:pwd123@db.example.com:5432/app"}`
	result := redactedString(t, input)

	if strings.Contains(result, "postgres://app:pwd123@db.example.com:5432/app") {
		t.Error("credentialed database URI was not redacted")
	}
	if !strings.Contains(result, "DATABASE_URL=REDACTED") {
		t.Errorf("expected credentialed URI replacement, got %q", result)
	}
}

func TestJSONLBytes_OpenSSHPrivateKeyBlock(t *testing.T) {
	content, err := json.Marshal("key:\n" + fakeOpenSSHPrivateKey + "\nend")
	if err != nil {
		t.Fatalf("marshal content: %v", err)
	}
	input := `{"type":"text","content":` + string(content) + `}`

	result := redactedString(t, input)
	if strings.Contains(result, openSSHPrivateKeyMarker("BEGIN")) || strings.Contains(result, openSSHPrivateKeyMarker("END")) {
		t.Errorf("private key block markers should be fully redacted, got %q", result)
	}
	if !strings.Contains(result, `key:\nREDACTED\nend`) {
		t.Errorf("expected whole private key block replacement, got %q", result)
	}
}

func TestJSONLBytes_DatabaseCredentialRedaction(t *testing.T) {
	t.Parallel()
	input := `{"type":"assistant","message":"dsn host=db.example.com user=svc password=secret dbname=app and env DB_PASSWORD=secret123","session_id":"ses_37273a1fdffegpYbwUTqEkPsQ0","file_path":"/tmp/TestE2E_ExistingFiles/controller.go"}`

	result := redactedString(t, input)
	for _, leaked := range []string{"password=secret", "DB_PASSWORD=secret123"} {
		if strings.Contains(result, leaked) {
			t.Fatalf("expected %q to be redacted, got: %s", leaked, result)
		}
	}
	for _, preserved := range []string{"ses_37273a1fdffegpYbwUTqEkPsQ0", "/tmp/TestE2E_ExistingFiles/controller.go"} {
		if !strings.Contains(result, preserved) {
			t.Fatalf("expected structural value %q to be preserved, got: %s", preserved, result)
		}
	}
}

func TestJSONLBytes_StructuredCredentialFieldsRedacted(t *testing.T) {
	t.Parallel()
	input := `{"type":"assistant","env":{"DB_PASSWORD":"correct-horse-db","REDIS_PASSWORD":"${REDIS_PASSWORD}","note":"correct-horse-db"},"db":{"password":"correct-horse-db","host":"db.example.com","user":"svc"},"session_id":"ses_37273a1fdffegpYbwUTqEkPsQ0"}`

	result := redactedString(t, input)
	for _, leaked := range []string{`"DB_PASSWORD":"correct-horse-db"`, `"password":"correct-horse-db"`} {
		if strings.Contains(result, leaked) {
			t.Fatalf("expected structured credential field %q to be redacted, got: %s", leaked, result)
		}
	}
	for _, preserved := range []string{
		`"DB_PASSWORD":"REDACTED"`,
		`"REDIS_PASSWORD":"${REDIS_PASSWORD}"`,
		`"password":"REDACTED"`,
		`"host":"db.example.com"`,
		`"user":"svc"`,
		`"note":"correct-horse-db"`,
		"ses_37273a1fdffegpYbwUTqEkPsQ0",
	} {
		if !strings.Contains(result, preserved) {
			t.Fatalf("expected %q to be preserved, got: %s", preserved, result)
		}
	}
}

func TestJSONLBytes_NormalizedCredentialKeysRedacted(t *testing.T) {
	t.Parallel()
	input := `{"type":"assistant","env":{"DB Password":"correct-horse-db","note":"correct-horse-db"},"session_id":"ses_37273a1fdffegpYbwUTqEkPsQ0"}`

	result := redactedString(t, input)
	for _, preserved := range []string{
		`"DB Password":"REDACTED"`,
		`"note":"correct-horse-db"`,
		"ses_37273a1fdffegpYbwUTqEkPsQ0",
	} {
		if !strings.Contains(result, preserved) {
			t.Fatalf("expected %q to be preserved, got: %s", preserved, result)
		}
	}
	if strings.Contains(result, `"DB Password":"correct-horse-db"`) {
		t.Fatalf("expected normalized credential key to be redacted, got: %s", result)
	}
}

func TestJSONLBytes_DottedCredentialKeysRedacted(t *testing.T) {
	t.Parallel()
	input := `{"config":{"db.password":"correct-horse-db","mysql.root.password":"correct-horse-mysql","note":"correct-horse-db"}}`

	result := redactedString(t, input)
	for _, redacted := range []string{
		`"db.password":"REDACTED"`,
		`"mysql.root.password":"REDACTED"`,
	} {
		if !strings.Contains(result, redacted) {
			t.Fatalf("expected %q in output, got: %s", redacted, result)
		}
	}
	if !strings.Contains(result, `"note":"correct-horse-db"`) {
		t.Fatalf("expected unrelated note field to be preserved, got: %s", result)
	}
}

func TestJSONLBytes_RootPasswordJSONKeysRedacted(t *testing.T) {
	t.Parallel()
	input := `{"env":{"MYSQL_ROOT_PASSWORD":"correct-horse-mysql","MONGO_INITDB_ROOT_PASSWORD":"correct-horse-mongo","MSSQL_SA_PASSWORD":"correct-horse-mssql"}}`

	result := redactedString(t, input)
	for _, redacted := range []string{
		`"MYSQL_ROOT_PASSWORD":"REDACTED"`,
		`"MONGO_INITDB_ROOT_PASSWORD":"REDACTED"`,
		`"MSSQL_SA_PASSWORD":"REDACTED"`,
	} {
		if !strings.Contains(result, redacted) {
			t.Fatalf("expected %q in output, got: %s", redacted, result)
		}
	}
	for _, leaked := range []string{"correct-horse-mysql", "correct-horse-mongo", "correct-horse-mssql"} {
		if strings.Contains(result, leaked) {
			t.Fatalf("expected %q to be redacted, got: %s", leaked, result)
		}
	}
}

func TestJSONLBytes_ObjectSkipPolicy(t *testing.T) {
	t.Parallel()
	// Objects with "type":"image", "type":"image_url", or "type":"base64" carry
	// binary payloads, not text; their data must be preserved
	// verbatim. The exemption covers "data" only — see
	// TestJSONLBytes_ImagePayloadSkipDoesNotCoverURL. Any other object has its
	// string values redacted normally.
	tests := []struct {
		name      string
		input     string
		preserved bool
	}{
		{
			name:      "image type is skipped",
			input:     `{"type":"image","data":"` + recognizedSecret + `"}`,
			preserved: true,
		},
		{
			name:      "image_url type skips only its data payload",
			input:     `{"type":"image_url","data":"` + recognizedSecret + `"}`,
			preserved: true,
		},
		{
			name:      "image_url url is not a binary payload and is scanned",
			input:     `{"type":"image_url","url":"` + recognizedSecret + `"}`,
			preserved: false,
		},
		{
			name:      "base64 type is skipped",
			input:     `{"type":"base64","data":"` + recognizedSecret + `"}`,
			preserved: true,
		},
		{
			name:      "text type is not skipped",
			input:     `{"type":"text","content":"` + recognizedSecret + `"}`,
			preserved: false,
		},
		{
			name:      "no type field is not skipped",
			input:     `{"content":"` + recognizedSecret + `"}`,
			preserved: false,
		},
		{
			name:      "non-string type is not skipped",
			input:     `{"type":42,"content":"` + recognizedSecret + `"}`,
			preserved: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := redactedString(t, tt.input)
			if tt.preserved {
				if !strings.Contains(got, recognizedSecret) {
					t.Errorf("expected secret to be preserved inside skipped object, got: %s", got)
				}
			} else {
				if strings.Contains(got, recognizedSecret) {
					t.Errorf("expected secret to be redacted, got: %s", got)
				}
				if !strings.Contains(got, "REDACTED") {
					t.Errorf("expected REDACTED in output, got: %s", got)
				}
			}
		})
	}
}

func TestRawLine_FilePaths(t *testing.T) {
	t.Parallel()
	assertRawRedactionCases(t, []stringRedactionCase{
		{
			name:  "temp directory path preserves filenames",
			input: "/tmp/TestE2E_Something3407889464/001/controller.go",
			want:  "/tmp/TestE2E_Something3407889464/001/controller.go",
		},
		{
			name:  "macOS private var folders path",
			input: "/private/var/folders/v4/31cd3cg52_sfrpb1mbtr7q7r0000gn/T/TestE2E_Something/controller",
			want:  "/private/var/folders/v4/31cd3cg52_sfrpb1mbtr7q7r0000gn/T/TestE2E_Something/controller",
		},
		{
			name:  "simple Go file path",
			input: "Reading file: /tmp/test/model.go",
			want:  "Reading file: /tmp/test/model.go",
		},
		{
			name:  "user home directory path",
			input: "/Users/peytonmontei/.claude/projects/something.jsonl",
			want:  "/Users/peytonmontei/.claude/projects/something.jsonl",
		},
		{
			name:  "multiple paths separated by newlines",
			input: "/tmp/test/controller.go\n/tmp/test/model.go\n/tmp/test/view.go",
			want:  "/tmp/test/controller.go\n/tmp/test/model.go\n/tmp/test/view.go",
		},
	})
}

func TestRawLine_JSONEscapeSequences(t *testing.T) {
	t.Parallel()
	assertRawRedactionCases(t, []stringRedactionCase{
		{
			name:  "newline escape not corrupted",
			input: `controller.go\nmodel.go\nview.go`,
			want:  `controller.go\nmodel.go\nview.go`,
		},
		{
			name:  "tab escape not corrupted",
			input: `something.go\tanother.go`,
			want:  `something.go\tanother.go`,
		},
		{
			name:  "backslash escape not corrupted",
			input: `C:\\Users\\test\\file.go`,
			want:  `C:\\Users\\test\\file.go`,
		},
	})
}

const toolUseID = "toolu_01Xk9mQ2vL8nR5tW1yB4cF7d"

func TestProviderKeyWithNoKeyNameIsRedacted(t *testing.T) {
	t.Parallel()
	const body = "q7Rz2LmX9vKc4TnB8sWd6YhF3gJp5QeA0uNi1ZoVxCbMrEtDyHkSaGfUwPlI7jO2" // 64 characters
	keys := map[string]string{
		"GitHub personal":     "gh" + "p_" + body[:36],
		"GitHub OAuth":        "gh" + "o_" + body[:36],
		"GitHub user":         "gh" + "u_" + body[:36],
		"GitHub server":       "gh" + "s_" + body[:36],
		"GitHub refresh":      "gh" + "r_" + body[:36],
		"GitHub fine-grained": "github" + "_pat_" + body[:60],
		"Anthropic":           "sk" + "-ant-" + body[:20],
		"Anthropic OAuth":     "sk" + "-ant-oat01-" + body[:40] + "-" + body[:50] + "AA",
		"OpenAI project":      "sk" + "-proj-" + body[:20],
		"gateway":             "sk" + "-" + body[:48],
		"gateway, short hex":  "sk" + "-" + "0f3a9c5e7b1d48260f3a9c5e7b1d4826",
		"Google":              "AI" + "za" + body[:35],
		"Google OAuth client": "GOC" + "SPX-" + body[:28],
		"Telegram bot":        "7123456789" + ":AA" + body[:33],
		"Slack bot":           "xo" + "xb-" + body[:10],
		"Slack user":          "xo" + "xp-" + body[:10],
		"Slack app":           "xo" + "xa-" + body[:10],
		"Slack refresh":       "xo" + "xr-" + body[:10],
		"Slack legacy":        "xo" + "xs-" + body[:10],
		"AWS long-term":       "AK" + "IA" + "Q7RZ2LMX5VKC4TNB",
		"AWS session":         "AS" + "IA" + "Q7RZ2LMX5VKC4TNB",
		"Supabase secret":     "sb" + "_secret_" + body[:20],
		"Supabase personal":   "sb" + "p_" + strings.ToLower(body[:20]),
		"private key block": "-----BEGIN " + "PRIVATE KEY-----\n" + body + "\n" + body + "\n" + body[:40] +
			"\n-----END " + "PRIVATE KEY-----",
	}
	for name, key := range keys {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if name != "private key block" {
				// Not JSON, so the line is masked as raw text.
				for _, before := range []string{`\n`, `\t`, `\u003c`} {
					in := `{"content":"one` + before + key + ` two`
					if got, want := redactedString(t, in), `{"content":"one`+before+`REDACTED two`; got != want {
						t.Errorf("got %q, want %q", got, want)
					}
				}
			}
			for _, around := range [][2]string{{"", ""}, {"use ", " now"}, {"改用", "。"}, {`{"argv":["`, `"]}`}} {
				got := redactedField(t, around[0]+key+around[1])
				if want := around[0] + "REDACTED" + around[1]; got != want {
					t.Errorf("around %q: got %q, want %q", around, got, want)
				}
			}
		})
	}
}

func TestWebhookAddressLosesItsToken(t *testing.T) {
	t.Parallel()
	const token = "q7Rz2LmX9vKc4TnB8sWd6YhF3gJp5QeA0uNi1ZoVxCbMrEtDyHkSaGfUwPlI7jO2_-Ab"
	cases := maskedAs(token,
		"post to https://discord.com/api/webhooks/123456789012345678/§ now",
		"https://discordapp.com/api/v10/webhooks/1234567890123456789/§",
	)
	cases = append(cases, maskedAs("7123456789"+":AA"+token[:33], "https://api.telegram.org/bot§/getMe")...)
	assertFieldRedactionCases(t, cases)
}

func TestIdentifierThatOnlyResemblesAProviderKeyIsKept(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"task-force-one-two-three-four-five", "disk-usage-of-the-whole-build-machine", "sk-short-name",
	} {
		if got := redactedField(t, text); got != text {
			t.Errorf("got %q, want %q", got, text)
		}
	}
}

func TestToolUseIDInFreeTextIsKept(t *testing.T) {
	t.Parallel()
	notice := "<task-notification>\n<tool-use-id>" + toolUseID + "</tool-use-id>\n<status>completed</status>\n</task-notification>"
	if got := redactedField(t, notice); got != notice {
		t.Errorf("as a string value: got %q, want it unchanged", got)
	}
	raw := `notification:\n` + toolUseID + ` done`
	if got := redactedString(t, raw); got != raw {
		t.Errorf("as a raw line: got %q, want it unchanged", got)
	}
}

func TestRealSecretsStillCaught(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
	}{
		{
			name:  "API key under a key that names one",
			input: "api_key=" + recognizedSecret,
		},
		{
			name:  "AWS access key (pattern-based)",
			input: "key=AKIAYRWQG5EJLPZLBYNP",
		},
		{
			name:  "GitHub personal access token",
			input: "token=ghp_1234567890abcdefghijklmnopqrstuvwxyzAB",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := redactedField(t, tt.input)
			if !strings.Contains(got, "REDACTED") {
				t.Errorf("redacted %q = %q, expected REDACTED somewhere", tt.input, got)
			}
		})
	}
}

func TestJSONLBytes_PathFieldsPreserved(t *testing.T) {
	t.Parallel()
	// Simulates a real agent log line with path fields that should NOT be redacted
	input := `{"session_id":"ses_37273a1fdffegpYbwUTqEkPsQ0","file_path":"/private/var/folders/v4/31cd3cg52_sfrpb1mbtr7q7r0000gn/T/test/controller.go","cwd":"/private/var/folders/v4/31cd3cg52_sfrpb1mbtr7q7r0000gn/T/test","root":"/private/var/folders/v4/31cd3cg52_sfrpb1mbtr7q7r0000gn/T/test","directory":"/tmp/TestE2E_ExistingFiles","content":"normal text here"}`

	result := redactedString(t, input)

	// Structural fields should be preserved
	mustContain := []string{
		"ses_37273a1fdffegpYbwUTqEkPsQ0", // session_id (skipped by *id rule)
		"/private/var/folders",           // file_path (skipped by path rule)
		"controller.go",                  // filename in file_path
		"/tmp/TestE2E_ExistingFiles",     // directory (skipped by path rule)
	}
	for _, s := range mustContain {
		if !strings.Contains(result, s) {
			t.Errorf("expected %q to be preserved, but result is: %s", s, result)
		}
	}

	// No false positives
	if strings.Contains(result, "REDACTED") {
		t.Errorf("expected no redactions in structural fields, got: %s", result)
	}
}

func TestJSONLBytes_PrettyPrintedJSON_IDsPreserved(t *testing.T) {
	t.Parallel()
	// Simulates OpenCode's pretty-printed JSON export format.
	// Its lines are not JSON each on their own, so the export must be read as
	// one document for the field policy to reach its IDs.
	input := `{
  "info": {
    "id": "ses_309461a8bffeQfY7CYDOUHX6VP",
    "slug": "misty-river",
    "directory": "/tmp/test-repo"
  },
  "messages": [
    {
      "info": {
        "id": "msg_cb99a444f001Ftd3kTVmr8XQHZ",
        "sessionID": "ses_309461a8bffeQfY7CYDOUHX6VP",
        "role": "user"
      },
      "parts": [
        {
          "id": "prt_cb99a443b001GE99vjBG60vHbF",
          "type": "text",
          "text": "hello world"
        }
      ]
    },
    {
      "info": {
        "id": "msg_cb99a444f001Ftd3kTVmr8XQHZ",
        "sessionID": "ses_309461a8bffeQfY7CYDOUHX6VP",
        "role": "assistant"
      },
      "parts": [
        {
          "id": "prt_cb99a6f2e0012koCcOJBSwRBwR",
          "type": "text",
          "text": "hello back"
        },
        {
          "id": "prt_cb99a6f2f001e98CKuwDKU3oWr",
          "type": "tool",
          "tool": "write",
          "callID": "call_abc123",
          "state": {
            "status": "completed",
            "input": {"filePath": "/tmp/test/hello.md"},
            "output": "wrote file",
            "metadata": {"files": [{"filePath": "/tmp/test/hello.md", "relativePath": "hello.md"}]}
          }
        }
      ]
    }
  ]
}`

	result := redactedString(t, input)

	// All IDs must be preserved (they're in "id"/"sessionID" fields which are skipped).
	mustContain := []string{
		"ses_309461a8bffeQfY7CYDOUHX6VP",
		"msg_cb99a444f001Ftd3kTVmr8XQHZ",
		"prt_cb99a443b001GE99vjBG60vHbF",
		"prt_cb99a6f2e0012koCcOJBSwRBwR",
		"prt_cb99a6f2f001e98CKuwDKU3oWr",
	}
	for _, s := range mustContain {
		if !strings.Contains(result, s) {
			t.Errorf("expected ID %q to be preserved, but it was corrupted in result", s)
		}
	}

	// No false positives on structural data.
	if strings.Contains(result, "REDACTED") {
		t.Errorf("expected no redactions in OpenCode export, got redacted content")
	}
}

func TestJSONLBytes_PrettyPrintedJSON_SecretsStillCaught(t *testing.T) {
	t.Parallel()
	// Even in pretty-printed JSON mode, actual secrets in content fields should
	// still be redacted.
	input := `{
  "info": {
    "id": "ses_test123"
  },
  "messages": [
    {
      "info": {
        "id": "msg_test456",
        "role": "assistant"
      },
      "parts": [
        {
          "id": "prt_test789",
          "type": "text",
          "text": "your api key is ` + recognizedSecret + `"
        }
      ]
    }
  ]
}`

	result := redactedString(t, input)

	// Secret in text content should be redacted.
	if strings.Contains(result, recognizedSecret) {
		t.Error("secret in text field was not redacted")
	}
	if !strings.Contains(result, "REDACTED") {
		t.Error("expected REDACTED in output")
	}

	// IDs should still be preserved.
	for _, id := range []string{"ses_test123", "msg_test456", "prt_test789"} {
		if !strings.Contains(result, id) {
			t.Errorf("ID %q should be preserved", id)
		}
	}
}

func TestJSONLBytes_SecretsInContentStillCaught(t *testing.T) {
	t.Parallel()
	// Path fields should be preserved, but secrets in content should be caught
	input := `{"file_path":"/tmp/test.go","content":"api_key=` + recognizedSecret + `"}`

	result := redactedString(t, input)

	// file_path should be preserved
	if !strings.Contains(result, "/tmp/test.go") {
		t.Error("file_path was incorrectly modified")
	}

	// Secret in content should be redacted
	if strings.Contains(result, recognizedSecret) {
		t.Error("secret in content field was not redacted")
	}
	if !strings.Contains(result, "REDACTED") {
		t.Error("expected REDACTED in output")
	}
}

// Pins a known gap: shell shorthand `--password=...` is not redacted because
// no detector matches `--password=` (no DB-prefix, no DSN structure, no URI).
func TestMysqlShellShorthandIsNotRedacted(t *testing.T) {
	t.Parallel()
	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "mysql cli flag",
			input: "mysql -u svc --password=hunter2 -h db.example.com app",
			want:  "mysql -u svc --password=hunter2 -h db.example.com app",
		},
		{
			name:  "psql cli flag",
			input: "psql --password=hunter2 -U svc -h db.example.com app",
			want:  "psql --password=hunter2 -U svc -h db.example.com app",
		},
	})
}

// Pins f(f(x)) == f(x): once-redacted output must not match any detector on
// a second pass.
func TestRedactionIsIdempotent(t *testing.T) {
	t.Parallel()
	inputs := []string{
		"DATABASE_URL=postgres://svc:hunter2@db.example.com/app",
		"DB_PASSWORD=hunter2",
		`conn=Server=db.example.com;User ID=svc;Password="se;cret;here";Encrypt=true`,
		"jdbc:postgresql://db.example.com:5432/app?user=svc&password=hunter2",
		"my key is " + recognizedSecret + " ok",
	}
	for _, input := range inputs {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			once := redactedField(t, input)
			twice := redactedField(t, once)
			if once != twice {
				t.Errorf("not idempotent for %q:\n  once:  %q\n  twice: %q", input, once, twice)
			}
		})
	}
}

// Pins keyed-JSON replacement as (key, value) rather than (path, value): a
// shared value under the same key name redacts in every context, not just
// the credential one. Conservative on purpose — flag if changed.
func TestJSONLBytes_CrossContextValueCollision(t *testing.T) {
	t.Parallel()
	input := `{"db":{"host":"db.example.com","user":"svc","password":"shared-secret"},"misc":{"password":"shared-secret"}}`

	result := redactedString(t, input)
	if strings.Contains(result, "shared-secret") {
		t.Errorf("expected shared-secret to be redacted in both contexts, got: %s", result)
	}
	if strings.Count(result, `"password":"REDACTED"`) != 2 {
		t.Errorf("expected both password fields redacted, got: %s", result)
	}
}

func TestJSONLBytes_ObjectUnderProtectedKeyIsScanned(t *testing.T) {
	t.Parallel()
	// A protected key (ends in "id") preserves its own scalar value and an
	// ids array it owns, but an object value re-enters normal evaluation:
	// each field is judged on its own name, so a secret nested under a
	// compound "*_id" key is still masked.
	input := `{"credentials_by_id":{"api_key":"` + recognizedSecret + `","session_id":"` + fakeAddress + `"}}`
	got := redactedString(t, input)
	if strings.Contains(got, `"api_key":"`+recognizedSecret+`"`) {
		t.Errorf("secret under a compound id key survived: %s", got)
	}
	if !strings.Contains(got, `"session_id":"`+fakeAddress+`"`) {
		t.Errorf("a genuine nested id field was rewritten: %s", got)
	}
}

func TestJSONLBytes_ImageObjectScansSiblingsButKeepsPayload(t *testing.T) {
	t.Parallel()
	// The binary payload (data/url) of an image object is preserved, but a
	// secret in a sibling field is masked: the skip is scoped to the
	// payload, not the whole object.
	const payload = "sk-ant-api03-DIFFERENTvZ9mZ2vL8nQ5rT1wY4bC7dF0gH3jE6"
	input := `{"type":"image","caption":"` + recognizedSecret + `","source":{"type":"base64","data":"` + payload + `"}}`
	got := redactedString(t, input)
	if strings.Contains(got, recognizedSecret) {
		t.Errorf("sibling secret survived the image skip: %s", got)
	}
	if !strings.Contains(got, payload) {
		t.Errorf("image payload was altered: %s", got)
	}
}

// TestJSONLBytes_ImagePayloadSkipDoesNotCoverURL pins the binary-payload
// exemption to "data". A url is an ordinary short string and is the one
// shape that routinely carries a credential; exempting it too — as this
// did until 2026-08-26 — let any object naming itself image_url hand a
// userinfo password or a signed query past every layer and out to
// the service unmasked. "type" is free text a model or an MCP tool
// writes into a recorded body, so that is not a corner.
func TestJSONLBytes_ImagePayloadSkipDoesNotCoverURL(t *testing.T) {
	t.Parallel()
	const payload = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk"
	const signedURL = "https://s3.example.com/shot.png?X-Amz-Credential=AKIAIOSFODNN7EXAMPLE&X-Amz-Signature=b4a1c9e77d2f5061"
	const userinfoURL = "https://svc:hunter2Passw0rd@images.example.com/shot.png"
	for _, typeName := range []string{"image", "image_url", "base64"} {
		t.Run(typeName, func(t *testing.T) {
			t.Parallel()
			in := `{"type":"` + typeName + `","url":"` + signedURL +
				`","thumbnail_url":"` + userinfoURL + `","data":"` + payload + `"}`
			got := redactedString(t, in)
			if strings.Contains(got, "AKIAIOSFODNN7EXAMPLE") {
				t.Errorf("signed url survived under type %q: %s", typeName, got)
			}
			if strings.Contains(got, "hunter2Passw0rd") {
				t.Errorf("userinfo password survived under type %q: %s", typeName, got)
			}
			if !strings.Contains(got, payload) {
				t.Errorf("binary data payload was altered under type %q: %s", typeName, got)
			}
		})
	}
}

// TestJSONLBytes_ImageLookalikeTypeIsScanned pins the object skip policy
// to exact type names: "type" is free text a model or an MCP tool
// writes, and a prefix match on "image" let any object naming itself
// image_metadata carry url and data past every detection layer.
func TestJSONLBytes_ImageLookalikeTypeIsScanned(t *testing.T) {
	t.Parallel()
	for _, typeName := range []string{"image_metadata", "image_reference", "images", "imagery"} {
		t.Run(typeName, func(t *testing.T) {
			t.Parallel()
			in := `{"type":"` + typeName + `","url":"` + recognizedSecret + `","data":"` + recognizedSecret + `"}`
			got := redactedString(t, in)
			if strings.Contains(got, recognizedSecret) {
				t.Errorf("secret survived under type %q: %s", typeName, got)
			}
		})
	}
}

// TestJSONLBytes_CredentialKeyMasksWholeValue pins the credential-key
// rule: a key naming its value a password masks the value whole. It used
// to apply only when nothing else had matched, so a password holding one
// recognizable token kept its remaining plaintext.
func TestJSONLBytes_CredentialKeyMasksWholeValue(t *testing.T) {
	t.Parallel()
	// The part before the slash is a token of a known format, so before the
	// fix the result was "REDACTED/rest".
	const value = recognizedSecret + "/rest"
	got := redactedString(t, `{"db_password":"`+value+`"}`)
	if want := `{"db_password":"REDACTED"}`; got != want {
		t.Errorf("redacted = %s, want %s", got, want)
	}
}

// TestCredentialedDBURIPasswordWithSlash pins the `/`-in-password case.
// credentialedURIPattern's userinfo classes exclude `/` so that an
// ordinary URL with `@` in its path does not read as credentials, and
// layer 5's gate only recognized a literal `password=` in the query
// string. Between them, a generated base64 password containing `/` —
// the common shape for a DATABASE_URL — left the machine in the clear.
func TestCredentialedDBURIPasswordWithSlash(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		"DATABASE_URL=postgres://svc:kQ8vTn2/Xw9pLm4Za@db.internal:5432/appdb",
		"postgresql://svc:kQ8vTn2/Xw9pLm4Za@db.internal:5432/appdb",
		"redis://:aB3/dEfGh1JkL@cache.internal:6379/0",
		"mongodb+srv://svc:pw/with/slashes@cluster.example.net/db",
		"amqp://svc:kQ8vTn2/Xw9pLm4Za@rabbit.internal:5672/vhost",
	} {
		got := redactedField(t, in)
		if strings.Contains(got, "kQ8vTn2") || strings.Contains(got, "Xw9pLm4Za") ||
			strings.Contains(got, "dEfGh1JkL") || strings.Contains(got, "with/slashes") {
			t.Errorf("credentialed DB URI password survived: %q -> %q", in, got)
		}
	}
}

// TestCredentialedURIDoesNotMaskAtInPath guards the reason the userinfo
// classes exclude `/` in the first place: relaxing it for http(s) would
// read a path containing `@` as user:password@host. The relaxed class
// is scoped to a closed list of non-http schemes, so these must survive.
func TestCredentialedURIDoesNotMaskAtInPath(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		"https://registry.npmjs.org:443/@scope/pkg",
		"http://example.com:8080/a@b",
	} {
		if got := redactedField(t, in); got != in {
			t.Errorf("ordinary URL was masked: %q -> %q", in, got)
		}
	}
}

// TestJSONLBytes_PrefixedCredentialKeyIsMasked pins that the structured
// and text spellings of one key agree. credentialValuePattern accepts a
// vendor token starting after a separator (APP_DB_PASSWORD=x is masked),
// but credentialJSONKeyRegex was anchored bare `^`, so the same key as a
// JSON field — the shape MCP tool results and parsed compose files take —
// was uploaded in the clear.
func TestJSONLBytes_PrefixedCredentialKeyIsMasked(t *testing.T) {
	t.Parallel()
	for _, key := range []string{
		"APP_DB_PASSWORD", "PROD_MYSQL_PWD", "SERVICE_PG_PASSWORD", "APP_REDIS_PASSWORD",
	} {
		const value = "hunter2-prod"
		got := redactedString(t, `{"env":{"`+key+`":"`+value+`"}}`)
		if strings.Contains(got, value) {
			t.Errorf("structured %s survived: %s", key, got)
		}
		// The text spelling must keep agreeing — it is the reference.
		if text := redactedField(t, key+"="+value); strings.Contains(text, value) {
			t.Errorf("text %s survived: %s", key, text)
		}
	}
	// A key with no separator before the vendor token is still not a
	// credential key, matching the text side's boundary exactly.
	if got := redactedString(t, `{"mydbpassword":"plainish"}`); !strings.Contains(got, "plainish") {
		t.Errorf("mydbpassword should not read as a credential key: %s", got)
	}
}

// TestJSONLBytes_CredentialKeyVerdictIsDeterministic pins that the same
// document redacts the same way every run. The credential verdict partly
// depends on the enclosing object (host+user siblings), but the dedup key
// was only (key, value) and Go randomizes map iteration, so whichever
// occurrence walk reached first decided both — masking the whole value on
// some runs and leaving "REDACTED/rest" on others.
func TestJSONLBytes_CredentialKeyVerdictIsDeterministic(t *testing.T) {
	t.Parallel()
	const value = "aB3dEfGh1JkLmN0pQrStUvWxYz2/rest"
	const doc = `{"svc":{"password":"` + value + `"},` +
		`"db":{"password":"` + value + `","host":"db.example.com","user":"svc"}}`
	want := redactedString(t, doc)
	for i := range 200 {
		if got := redactedString(t, doc); got != want {
			t.Fatalf("run %d differs:\n got %s\nwant %s", i, got, want)
		}
	}
	if strings.Contains(want, "rest") {
		t.Errorf("credential value kept its remainder in the clear: %s", want)
	}
}

// TestDatabaseURLPasswordWithPercent pins that a query-string password
// is found in the raw text. url.Query drops any pair whose value holds
// an invalid percent escape, which made the whole URL read as
// password-free and leave the machine unmasked.
func TestDatabaseURLPasswordWithPercent(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		"postgresql://db.example.com/app?user=svc&password=p%ssw0rd",
		"mysql://db.example.com/app?password=100%sure&user=svc",
	} {
		got := redactedString(t, in)
		if strings.Contains(got, "ssw0rd") || strings.Contains(got, "sure") {
			t.Errorf("database URL password survived: %q -> %q", in, got)
		}
	}
}

// TestJSONLBytes_CredentialKeyInsideAnEmbeddedJSONString pins the
// spelling the key-name rule was blind to until 2026-09-14.
//
// A rawcall carries JSON inside JSON constantly: a tool_result's
// content, an MCP answer, a Read of a .json config file all arrive as a
// *string* holding a JSON document, and the keys inside it are the same
// keys. The walk therefore enters such a string as a document.
//
// The password reads as words on purpose: one shaped like a secret is
// caught by the text rule and would prove nothing about this one.
func TestJSONLBytes_CredentialKeyInsideAnEmbeddedJSONString(t *testing.T) {
	t.Parallel()
	const password = "hunter2hunter"
	const embedded = `{"db_password": "` + password + `", "host": "db.internal"}`

	got := redactedField(t, embedded)
	if strings.Contains(got, password) {
		t.Errorf("a value under a db_password key left unmasked inside an embedded JSON string: %s", got)
	}
	if !strings.Contains(got, "db.internal") {
		t.Errorf("masking swallowed the document around the credential: %s", got)
	}

	// The two spellings of one value must not disagree: the structured
	// form has always been masked, and that is what the string form is
	// being held to.
	if structured := redactedString(t, embedded); strings.Contains(structured, password) {
		t.Errorf("structured spelling regressed: %s", structured)
	}
}

func TestJSONLBytes_CredentialKeyVerdictAgreesInStructureAndInAnEmbeddedString(t *testing.T) {
	t.Parallel()
	const password = "hunter2hunter"
	cases := []struct {
		name     string
		document string
		masked   bool
	}{
		{name: "UnderscoredVendorKey", document: `{"db_password":"` + password + `"}`, masked: true},
		{name: "DottedVendorKey", document: `{"database.password":"` + password + `"}`, masked: true},
		{name: "SpacedVendorKey", document: `{"db password":"` + password + `"}`, masked: true},
		{name: "HyphenatedVendorKey", document: `{"mysql-root-pwd":"` + password + `"}`, masked: true},
		{name: "SeparatedPrefixBeforeVendorKey", document: `{"APP_DB_PASSWORD":"` + password + `"}`, masked: true},
		{name: "GenericKeyBesideHostAndUser", document: `{"host":"db.internal","user":"svc","password":"` + password + `"}`, masked: true},
		{name: "GenericKeyWithNoCredentialSiblings", document: `{"note":"deploy the service","password":"` + password + `"}`, masked: false},
		{name: "VendorTokenWithoutSeparator", document: `{"mydbpassword":"` + password + `"}`, masked: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			structured := redactedString(t, tc.document)
			if masked := !strings.Contains(structured, password); masked != tc.masked {
				t.Errorf("structured spelling masked = %t, want %t: %s", masked, tc.masked, structured)
			}
			embedded := redactedField(t, tc.document)
			if masked := !strings.Contains(embedded, password); masked != tc.masked {
				t.Errorf("embedded spelling masked = %t, want %t: %s", masked, tc.masked, embedded)
			}
			if embedded != structured {
				t.Errorf("the document walk and the text rule read one document differently: %s against %s", structured, embedded)
			}
		})
	}
}

func TestJSONLBytes_CredentialKeyInTextSpellings(t *testing.T) {
	t.Parallel()
	const password = "hunter2hunter"
	cases := []struct {
		name string
		text string
	}{
		{name: "EnvironmentAssignment", text: "DB_PASSWORD=" + password},
		{name: "YAMLBlock", text: "database:\n  db_password: " + password + "\n  host: db.internal\n"},
		{name: "ProseNamingTheKey", text: "the db_password: " + password + " was rotated"},
		{name: "DocumentWrappedInProse", text: `tool said {"db_password": "` + password + `"} and stopped`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := redactedField(t, tc.text)
			if strings.Contains(got, password) {
				t.Errorf("a value under a db_password key left unmasked: %s", got)
			}
		})
	}
}

// TestJSONLBytes_CredentialInArrayIsRedactedToo pins the 2026-09-16
// fix. An array has no field names, so its elements are walked with an
// empty key and the key-name credential layer can never reach them. A
// password matches no format layer either, so nothing at all recognized the array copy, and a record went out with
// "password":"REDACTED" beside "argv":[...,"hunter2hunter"]. That reads
// as redacted, which is the worse half: nobody looks at it again.
func TestJSONLBytes_CredentialInArrayIsRedactedToo(t *testing.T) {
	t.Parallel()
	const password = "hunter2hunter"
	input := `{"db":{"password":"` + password + `","host":"db.internal","user":"svc"},` +
		`"argv":["psql","-d","app","` + password + `"]}`

	result := redactedString(t, input)
	if strings.Contains(result, password) {
		t.Fatalf("the password survived somewhere in %s", result)
	}
	for _, preserved := range []string{
		`"password":"REDACTED"`,
		`"host":"db.internal"`,
		`"user":"svc"`,
		`"psql"`,
		`"app"`,
	} {
		if !strings.Contains(result, preserved) {
			t.Fatalf("expected %q to be preserved, got: %s", preserved, result)
		}
	}
}

// awsAccessKeyID and slackToken assemble their fixtures from fragments so no
// complete credential-shaped literal appears verbatim in source, mirroring
// the Supabase helpers above.
func awsAccessKeyID(prefix, body string) string { return prefix + body }

func slackToken(kind, body string) string { return "xo" + "x" + kind + "-" + body }

// TestAWSAccessKeyIDInFreeText covers AWS access key ids captured without a
// secret access key nearby. betterleaks' rule is composite and needs one
// within five lines, so an id on its own reaches no other layer.
func TestAWSAccessKeyIDInFreeText(t *testing.T) {
	t.Parallel()

	longTerm := awsAccessKeyID("AKIA", "YRWQG5EJLPZLBYNP")
	temporary := awsAccessKeyID("ASIA", "YRWQG5EJLPZLBYNP")
	bearer := awsAccessKeyID("ABIA", "YRWQG5EJLPZLBYNP")
	contextual := awsAccessKeyID("ACCA", "YRWQG5EJLPZLBYNP")

	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "bare long-term key id in prose",
			input: "the key is " + longTerm + " and it still works",
			want:  "the key is REDACTED and it still works",
		},
		{
			name:  "credentials-file assignment with spaces around the equals sign",
			input: "aws_access_key_id = " + longTerm,
			want:  "aws_access_key_id = REDACTED",
		},
		{
			name:  "env-style assignment",
			input: "AWS_ACCESS_KEY_ID=" + longTerm,
			want:  "AWS_ACCESS_KEY_ID=REDACTED",
		},
		{
			name:  "temporary session key id",
			input: temporary,
			want:  "REDACTED",
		},
		{
			name:  "bearer token id",
			input: bearer,
			want:  "REDACTED",
		},
		{
			name:  "context-specific credential id",
			input: contextual,
			want:  "REDACTED",
		},
		{
			// betterleaks skips values ending in EXAMPLE. This layer masks
			// them anyway: masking a documented placeholder costs nothing,
			// and a real key that merely looks like one costs the record.
			name:  "documented EXAMPLE placeholder is masked anyway",
			input: awsAccessKeyID("AKIA", "IOSFODNN7EXAMPLE"),
			want:  "REDACTED",
		},
	})
}

// TestAWSAccessKeyIDOverRedactionGuards pins the shape the pattern refuses:
// the prefix needs its full 16-character uppercase base32 body, and a
// lowercase value is not an access key id.
func TestAWSAccessKeyIDOverRedactionGuards(t *testing.T) {
	t.Parallel()

	short := awsAccessKeyID("AKIA", "YRWQG5EJLPZLBYN") // 15-char body
	lower := "akia" + "yrwqg5ejlpzlbynp"

	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "prefix with a 15-char body is preserved",
			input: short,
			want:  short,
		},
		{
			name:  "lowercase lookalike is preserved",
			input: lower,
			want:  lower,
		},
		{
			name:  "bare AKIA prefix in prose is preserved",
			input: "AWS key ids start with AKIA",
			want:  "AWS key ids start with AKIA",
		},
	})
}

// TestSlackTokenRedacted covers the xox<letter>- token family. betterleaks
// recognizes today's body shapes, but each of its rules pins one; these cases
// pin that the prefix alone is enough, so a body-shape change cannot reopen
// the gap.
func TestSlackTokenRedacted(t *testing.T) {
	t.Parallel()

	bot := slackToken("b", "2026091901-2026091902-aBcDeFgHiJkLmNoPqRsTuVwX")
	user := slackToken("p", "2026091901-2026091902-2026091903-aBcDeFgHiJkL")
	driftedBot := slackToken("b", "2026-2026-aaaa-bbbb")
	driftedConfig := slackToken("e", "2026-aaaa-bbbb-cccc")

	assertFieldRedactionCases(t, []stringRedactionCase{
		{
			name:  "bot token in prose",
			input: "use " + bot + " for the webhook",
			want:  "use REDACTED for the webhook",
		},
		{
			name:  "user token in an env-style assignment",
			input: "SLACK_TOKEN=" + user,
			want:  "SLACK_TOKEN=REDACTED",
		},
		{
			name:  "bot token whose body drifted from the catalogued shape",
			input: "token " + driftedBot + " here",
			want:  "token REDACTED here",
		},
		{
			name:  "configuration token whose body drifted from the catalogued shape",
			input: driftedConfig,
			want:  "REDACTED",
		},
		{
			name:  "prefix with a too-short body is preserved",
			input: slackToken("b", "12345"),
			want:  slackToken("b", "12345"),
		},
	})
}

// TestAWSAndSlackTokenBoundaries is the AWS and Slack half of
// TestSupabaseProviderTokenBoundaries: a leading \b would let an id glued to
// a preceding word character slip past, and with low-entropy bodies no other
// layer stands behind this one. Each case fails if a leading anchor is
// reintroduced.
func TestAWSAndSlackTokenBoundaries(t *testing.T) {
	t.Parallel()

	keyID := awsAccessKeyID("AKIA", "YRWQG5EJLPZLBYNP")
	token := slackToken("b", "2026-2026-aaaa-bbbb")

	assertRawRedactionCases(t, []stringRedactionCase{
		{
			name:  "access key id glued to a preceding word char",
			input: "x" + keyID,
			want:  "xREDACTED",
		},
		{
			name:  "access key id preceded by a literal JSON escape letter",
			input: `first line\n` + keyID,
			want:  `first line\nREDACTED`,
		},
		{
			name:  "slack token glued to a preceding word char",
			input: "x" + token,
			want:  "xREDACTED",
		},
		{
			name:  "slack token preceded by a literal JSON escape letter",
			input: `first line\n` + token,
			want:  `first line\nREDACTED`,
		},
	})
}

func TestJSONLBytes_AWSAndSlackTokensMalformedLineFallback(t *testing.T) {
	t.Parallel()

	cases := []struct{ name, secret string }{
		{"access key id", awsAccessKeyID("AKIA", "YRWQG5EJLPZLBYNP")},
		{"slack token", slackToken("b", "2026-2026-aaaa-bbbb")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line := `{"content":"line1\n` + tc.secret + `"} <-- truncated`
			got := redactedString(t, line)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("secret survived JSONL fall-back redaction: %q", got)
			}
			if !strings.Contains(got, "REDACTED") {
				t.Fatalf("expected REDACTED placeholder in %q", got)
			}
		})
	}
}

// TestJSONLBytes_AWSAndSlackTokensRedacted drives both formats through the
// field-aware JSONL path in the two places a session line carries free text:
// a user message content string and an assistant text block.
func TestJSONLBytes_AWSAndSlackTokensRedacted(t *testing.T) {
	t.Parallel()

	keyID := awsAccessKeyID("AKIA", "YRWQG5EJLPZLBYNP")
	token := slackToken("b", "2026091901-2026091902-aBcDeFgHiJkLmNoPqRsTuVwX")

	cases := []struct{ name, line, secret string }{
		{
			name:   "user message content string",
			line:   `{"type":"user","message":{"role":"user","content":"my key is ` + keyID + ` ok"}}`,
			secret: keyID,
		},
		{
			name:   "assistant text block",
			line:   `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"set it to ` + token + ` first"}]}}`,
			secret: token,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := redactedString(t, tc.line)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("secret survived JSONL redaction: %q", got)
			}
			if !strings.Contains(got, "REDACTED") {
				t.Fatalf("expected REDACTED placeholder in %q", got)
			}
		})
	}
}
