package lifecycle_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/harness/proxytest"
)

func TestEnableAndDoctorOfAnInnerProjectSayNothingOfSessionFilesTheOuterProjectReads(t *testing.T) {
	e := newEnv(t)
	e.startProxy()
	inner := e.below("inner")
	e.earlierSessionIn(inner, "s-earlier")
	still := e.earlierSessionIn(inner, "s-still-written")
	e.enable(proxytest.WithProxy)
	appendLine(t, still, `{"type":"user","message":{"id":"later"}}`)

	e.stdout.Reset()
	if err := e.machine().Enable(t.Context(), inner, choices(proxytest.WithProxy), e.io()); err != nil {
		t.Fatalf("enable inner: %v\nstdout: %s", err, e.stdout)
	}
	if out := e.stdout.String(); !strings.Contains(out, earlierSessionsLine(0, time.Time{})) {
		t.Errorf("enable of the inner project = %q, want %q: the outer project reads its earlier sessions", out, earlierSessionsLine(0, time.Time{}))
	}

	for run := range 2 {
		e.stdout.Reset()
		if _, err := e.machine().Doctor(t.Context(), inner, e.io()); err != nil {
			t.Fatal(err)
		}
		out := e.stdout.String()
		for _, absent := range []string{"predate its grant", "did not report"} {
			if strings.Contains(out, absent) {
				t.Errorf("doctor %d of the inner project says %q:\n%s", run+1, absent, out)
			}
		}
		if registered := regexp.MustCompile(`registered \d+ session`).FindString(out); registered != "" {
			t.Errorf("doctor %d of the inner project says %q:\n%s", run+1, registered, out)
		}
	}
}
