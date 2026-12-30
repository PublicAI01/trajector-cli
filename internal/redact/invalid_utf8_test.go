package redact_test

import (
	"strings"
	"testing"
)

const badByte = "\xff"

func TestValueWithAnInvalidUTF8ByteIsMasked(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, in, want string }{
		{
			"secret beside the byte",
			`{"content":"a` + badByte + `b ` + recognizedSecret + ` end"}`,
			"{\"content\":\"a\ufffdb REDACTED end\"}",
		},
		{
			"address beside the byte",
			`{"content":"a` + badByte + ` ` + fakeAddress + `"}`,
			"{\"content\":\"a\ufffd [REDACTED_EMAIL]\"}",
		},
		{
			"value under a key with the byte",
			`{"no` + badByte + `te":"` + recognizedSecret + `"}`,
			`{"no` + badByte + `te":"REDACTED"}`,
		},
		{
			"value named by a key with the byte",
			`{"` + badByte + `_api_key":"` + fakeAlnum20 + `"}`,
			`{"` + badByte + `_api_key":"REDACTED"}`,
		},
		{
			"array element",
			`{"argv":["` + badByte + `` + recognizedSecret + `"]}`,
			"{\"argv\":[\"\ufffdREDACTED\"]}",
		},
		{
			"nothing to mask",
			`{"content":"a` + badByte + `b","n":[1, 2]}`,
			`{"content":"a` + badByte + `b","n":[1, 2]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := redactedString(t, tt.in); got != tt.want {
				t.Errorf("record: got %q, want %q", got, tt.want)
			}
			if got := strings.TrimSuffix(redactSegmentLines(t, tt.in+"\n"), "\n"); got != tt.want {
				t.Errorf("session line: got %q, want %q", got, tt.want)
			}
		})
	}
}
