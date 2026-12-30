package redact_test

import (
	"strings"
	"testing"
)

func TestSecretFoundByTheScanner_WordIsMaskedOnlyWhereItWasFound(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"service named like its password": {
			"env:\n  POSTGRES_PASSWORD: postgres\n  POSTGRES_USER: postgres\nimage: postgres:16\nurl: postgres://postgres:postgres@localhost/postgres",
			"env:\n  POSTGRES_PASSWORD: REDACTED\n  POSTGRES_USER: postgres\nimage: postgres:16\nurl: REDACTED",
		},
		"web address": {
			"service: gateway\nurl: https://admin:gateway@db.internal/x",
			"service: gateway\nurl: REDACTED",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := redactedField(t, tc.in); got != tc.want {
				t.Errorf("in   %q\ngot  %q\nwant %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSecretFoundByTheScanner_OtherThanAWordIsMaskedEverywhere(t *testing.T) {
	const password = "gateway42x"
	in := "url: https://admin:" + password + "@db.internal/x\nretry with " + password
	if got := redactedField(t, in); strings.Contains(got, password) {
		t.Errorf("%q went out unmasked in %q", password, got)
	}
}
