package lifecycle_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/follow/discover"
	"github.com/PublicAI01/trajector-cli/internal/harness/proxytest"
	"github.com/PublicAI01/trajector-cli/internal/lifecycle"
)

// earlierSessionIn writes a session file of one line where Claude Code
// keeps one for a session that ran in dir, written before any grant.
func (e *env) earlierSessionIn(dir, sid string) string {
	e.t.Helper()
	proxytest.RequireSessionSources(e.t)
	path := filepath.Join(e.sessionFilesRoot(), discover.Encode(dir), sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user","message":{"id":"`+sid+`"}}`+"\n"), 0o644); err != nil {
		e.t.Fatal(err)
	}
	at := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, at, at); err != nil {
		e.t.Fatal(err)
	}
	return path
}

func TestTheWalksOfAnOuterProjectLeaveTheSessionsOfAnInnerOneItHasNotRegistered(t *testing.T) {
	e := newEnv(t)
	e.startProxy()
	outer, inner := e.canonicalRoot(), e.below("inner")
	e.earlierSessionIn(inner, "s-inner")
	atOuter := e.earlierSessionIn(outer, "s-outer")
	skip := lifecycle.EnableChoices{Shape: proxytest.WithProxy, SkipEarlier: true}
	if err := e.machine().Enable(t.Context(), inner, skip, e.io()); err != nil {
		t.Fatalf("enable inner: %v\nstdout: %s", err, e.stdout)
	}

	e.enable(proxytest.WithProxy)
	if got := e.registeredPaths(outer); !slices.Equal(got, []string{atOuter}) {
		t.Errorf("outer registry after enable = %q, want only %s", got, atOuter)
	}
	if _, err := e.machine().Doctor(t.Context(), outer, e.io()); err != nil {
		t.Fatal(err)
	}
	if got := e.registeredPaths(outer); !slices.Equal(got, []string{atOuter}) {
		t.Errorf("outer registry after doctor = %q, want only %s", got, atOuter)
	}
	if got := e.registeredPaths(inner); len(got) != 0 {
		t.Errorf("inner registry = %q, want nothing: its earlier sessions were skipped", got)
	}
}

func TestAWalkOfAnOuterProjectLeavesTheSessionsOfAnInnerOneUntilItIsDisabled(t *testing.T) {
	e := newEnv(t)
	e.startProxy()
	outer, inner := e.canonicalRoot(), e.below("inner")
	path := e.earlierSessionIn(inner, "s-inner")
	atOuter := e.earlierSessionIn(outer, "s-outer")
	if err := e.machine().Enable(t.Context(), inner, choices(proxytest.WithProxy), e.io()); err != nil {
		t.Fatalf("enable inner: %v\nstdout: %s", err, e.stdout)
	}
	e.machine().ReadSessionFiles(t.Context(), inner, discardIO())
	read := e.registeredFiles(inner)
	if len(read) != 1 || read[0].NextSegment == 0 {
		t.Fatalf("inner registry = %+v, want its session read", read)
	}

	e.enable(proxytest.WithProxy)

	if got := e.registeredPaths(outer); !slices.Equal(got, []string{atOuter}) {
		t.Errorf("outer registry after its walk = %q, want only %s", got, atOuter)
	}
	if got := e.registeredPaths(inner); !slices.Equal(got, []string{path}) {
		t.Errorf("inner registry = %q, want %s", got, path)
	}

	if err := e.machine().Disable(t.Context(), inner, false, e.io()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.machine().Doctor(t.Context(), outer, e.io()); err != nil {
		t.Fatal(err)
	}

	var taken []proxytest.RegisteredFile
	for _, f := range e.registeredFiles(outer) {
		if f.Path == path {
			taken = append(taken, f)
		}
	}
	if len(taken) != 1 || taken[0].NextSegment != read[0].NextSegment || taken[0].Offset != read[0].Offset {
		t.Errorf("outer entry of the inner session after the inner project was disabled = %+v, want it on from %+v", taken, read[0])
	}
}
