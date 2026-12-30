package sessionline_test

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/PublicAI01/trajector-cli/internal/sessionline"
)

func FuzzParse_AcceptsExactlyAJSONObjectAndKeepsItsBytes(f *testing.F) {
	for _, seed := range []string{
		"", " \t\r\n", "null", `"{}"`, `[{}]`, `{}`, " \t{\"a\":1}\r\n", `{"a":1} {"b":2}`,
		"\v{}", "\ufeff{}", `{"cwd":"/srv/wo`, "{\"type\":\"\xff\"}", `{"type":"user","n":1.50}`,
	} {
		f.Add([]byte(seed))
	}

	f.Fuzz(func(t *testing.T, line []byte) {
		given := bytes.Clone(line)
		parsed, ok := sessionline.Parse(line)
		var document any
		err := json.Unmarshal(line, &document)
		if _, isObject := document.(map[string]any); ok != (err == nil && isObject) {
			t.Fatalf("Parse(%q) ok = %v, but it decodes as %T (%v)", line, ok, document, err)
		}
		if !ok {
			return
		}
		_ = parsed.Fields()
		if parsed.Text() != string(given) {
			t.Errorf("Text() = %q, want %q", parsed.Text(), given)
		}
	})
}

func FuzzFields_ReadsEachFieldOnItsOwn(f *testing.F) {
	f.Add(`"assistant"`, `"/srv/work/project-alpha"`, `3`, `true`, `"msg_1"`, `""`, `"weighing two options"`)
	f.Add(`7`, `null`, `1.5`, `"yes"`, `{"id":"msg_1"}`, `null`, `[""]`)
	f.Add(`"\ud800"`, `"\u002fsrv"`, `-0`, `false`, `[]`, `"\n"`, `{"thinking":""}`)
	f.Add(`{}`, "\"\xff\"", `99999999999999999999`, `1`, `null`, `"\u0000"`, `7`)
	f.Add(`"user"`, `["/srv"]`, `1e2`, `null`, `"\""`, `" "`, `true`)

	f.Fuzz(func(t *testing.T, kind, cwd, index, sidechain, id, reasoning, moreReasoning string) {
		for _, value := range []string{kind, cwd, index, sidechain, id, reasoning, moreReasoning} {
			if !json.Valid([]byte(value)) {
				t.Skip("not a JSON value")
			}
		}
		line := `{"type":` + kind + `,"cwd":` + cwd + `,"apiBlockIndex":` + index + `,"isSidechain":` + sidechain +
			`,"message":{"content":[{"thinking":` + reasoning + `},` + moreReasoning + `,{"thinking":` + moreReasoning + `}],"id":` + id +
			`},"agentId":"a1"}`
		parsed, ok := sessionline.Parse([]byte(line))
		if !ok {
			t.Fatalf("not a session line: %q", line)
		}

		want := sessionline.Fields{
			Type:      stringOrAbsent(t, kind),
			Cwd:       stringOrAbsent(t, cwd),
			MessageID: stringOrAbsent(t, id),
			AgentID:   "a1",
			Sidechain: strings.TrimSpace(sidechain) == "true",
		}
		if n, err := strconv.Atoi(strings.TrimSpace(index)); err == nil {
			want.BlockIndex, want.HasBlockIndex = n, true
		}
		var bare struct{ Thinking json.RawMessage }
		_ = json.Unmarshal([]byte(moreReasoning), &bare)
		for _, value := range []string{reasoning, string(bare.Thinking), moreReasoning} {
			text, isString := decoded(t, value).(string)
			switch {
			case isString && text == "":
				want.Reasoning.Empty++
			case isString:
				want.Reasoning.WithText++
			}
		}
		if got := parsed.Fields(); got != want {
			t.Errorf("%q\n got %+v\nwant %+v", line, got, want)
		}
	})
}

func stringOrAbsent(t *testing.T, value string) string {
	t.Helper()
	s, _ := decoded(t, value).(string)
	return s
}

func decoded(t *testing.T, value string) any {
	t.Helper()
	if value == "" {
		return nil
	}
	var v any
	if err := json.Unmarshal([]byte(value), &v); err != nil {
		t.Fatal(err)
	}
	return v
}
