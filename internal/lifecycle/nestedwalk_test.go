package lifecycle_test

import (
	"encoding/json/v2"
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

// sentSegments is the segment index of every segment stored since the
// last call, by session file.
func (e *env) sentSegments() map[string][]int {
	e.t.Helper()
	sent := map[string][]int{}
	for _, rec := range e.takeRecords() {
		if rec.Kind != "segment" {
			continue
		}
		var seg struct {
			SessionID    string `json:"session_id"`
			File         string `json:"file"`
			SegmentIndex int    `json:"segment_index"`
		}
		if err := json.Unmarshal(rec.Raw, &seg); err != nil {
			e.t.Fatal(err)
		}
		key := seg.SessionID + "/" + cmpOrMain(seg.File)
		sent[key] = append(sent[key], seg.SegmentIndex)
	}
	return sent
}

func TestASessionFileReadAtTwoPathsOfOneProjectKeepsTheEntryThatReadFurther(t *testing.T) {
	for _, settle := range []struct {
		name string
		run  func(e *env)
	}{
		{"doctor", func(e *env) { e.doctor() }},
		{"finish of an upgrade", func(e *env) {
			if err := e.machine().FinishUpgrade(e.t.Context()); err != nil {
				e.t.Fatal(err)
			}
		}},
	} {
		t.Run(settle.name, func(t *testing.T) {
			proxytest.RequireSessionSources(t)
			e := newEnv(t)
			e.aProxylessTarget()
			e.enableProject()
			e.injectWithProxy()
			root := e.canonicalRoot()
			path := e.putSessionFile(discover.Encode(root)+"/"+nestedSession+".jsonl", "")
			linked := filepath.Join(e.sessionFilesRoot(), discover.Encode(e.below("wt")), nestedSession+".jsonl")
			if err := os.MkdirAll(filepath.Dir(linked), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(path, linked); err != nil {
				t.Fatal(err)
			}
			e.registerFile(root, path, "")
			for _, id := range []string{"m-0", "m-1"} {
				appendLine(t, path, `{"type":"assistant","sessionId":"`+nestedSession+`","message":{"id":"`+id+`","role":"assistant"}}`)
				e.machine().ReadSessionFiles(t.Context(), root, discardIO())
			}
			e.sandbox.PlaceEntry(proxytest.ProjectIDHash(root), linked)

			settle.run(e)

			if got := e.registeredPaths(root); !slices.Equal(got, []string{path}) {
				t.Errorf("registry = %q, want only %q", got, path)
			}
		})
	}
}

func TestASessionFileWithAnEntryInAnOuterAndAnInnerProjectKeepsTheInnerOneOnFromTheFurtherCursor(t *testing.T) {
	for _, settle := range []struct {
		name string
		run  func(e *env)
	}{
		{"doctor", func(e *env) { e.doctor() }},
		{"finish of an upgrade", func(e *env) {
			if err := e.machine().FinishUpgrade(e.t.Context()); err != nil {
				e.t.Fatal(err)
			}
		}},
	} {
		t.Run(settle.name, func(t *testing.T) {
			proxytest.RequireSessionSources(t)
			e := newEnv(t)
			e.aProxylessTarget()
			e.enableProject()
			e.injectWithProxy()
			outer, inner := e.canonicalRoot(), e.below("inner")
			e.grantRoot(inner, "tok-inner")
			proxytest.ProjectSettings(t, inner).Inject(e.deps.ExecPath, "")
			path := filepath.Join(e.sessionFilesRoot(), discover.Encode(inner), nestedSession+".jsonl")
			e.registerFile(outer, path, "inner")
			e.sandbox.PlaceEntry(proxytest.ProjectIDHash(inner), path)
			e.putSessionFile(discover.Encode(inner)+"/"+nestedSession+".jsonl", "")
			line := func(id string) string {
				return `{"type":"assistant","sessionId":"` + nestedSession + `","message":{"id":"` + id + `","role":"assistant"}}`
			}
			for _, id := range []string{"m-0", "m-1", "m-2"} {
				appendLine(t, path, line(id))
				e.machine().ReadSessionFiles(t.Context(), outer, discardIO())
			}
			e.machine().ReadSessionFiles(t.Context(), inner, discardIO())
			further := e.registeredFiles(outer)[0]
			e.sentSegments()

			settle.run(e)

			if got := e.registeredPaths(outer); len(got) != 0 {
				t.Errorf("outer registry = %q, want nothing", got)
			}
			files := e.registeredFiles(inner)
			if len(files) != 1 || files[0].NextSegment != further.NextSegment || files[0].Offset != further.Offset {
				t.Fatalf("inner registry = %+v, want one entry on from %+v", files, further)
			}
			appendLine(t, path, line("m-3"))
			e.machine().ReadSessionFiles(t.Context(), inner, discardIO())
			if got := e.sentSegments(); !slices.Equal(got[nestedSession+"/main"], []int{further.NextSegment}) || len(got) != 1 {
				t.Errorf("segments sent after = %v, want only index %d", got, further.NextSegment)
			}
		})
	}
}

// registrySettles are the two runs that settle this device's registries:
// doctor in dir, and the finish of an upgrade. walks says the run
// registers the earlier sessions of dir's project itself.
var registrySettles = []struct {
	name  string
	walks bool
	run   func(e *env, dir string) error
}{
	{"doctor", true, func(e *env, dir string) error {
		_, err := e.machine().Doctor(e.t.Context(), dir, e.io())
		return err
	}},
	{"finish of an upgrade", false, func(e *env, _ string) error {
		return e.machine().FinishUpgrade(e.t.Context())
	}},
}

// innerRevokedWithItsEntry enables the project root and a directory
// inside it as a project of its own, has the inner project read a
// session of its own, and revokes the inner grant without removing its
// registry, as a disable cut short after the revocation leaves it. It
// returns the outer root, the inner root, the inner session file, the
// inner entry as it was read, and an earlier session of the outer
// project.
func innerRevokedWithItsEntry(t *testing.T) (e *env, outer, inner, path string, read proxytest.RegisteredFile, atOuter string) {
	t.Helper()
	e = newEnv(t)
	e.startProxy()
	outer, inner = e.canonicalRoot(), e.below("inner")
	path = e.earlierSessionIn(inner, "s-inner")
	atOuter = e.earlierSessionIn(outer, "s-outer")
	if err := e.machine().Enable(t.Context(), inner, choices(proxytest.WithProxy), e.io()); err != nil {
		t.Fatalf("enable inner: %v\nstdout: %s", err, e.stdout)
	}
	e.machine().ReadSessionFiles(t.Context(), inner, discardIO())
	files := e.registeredFiles(inner)
	if len(files) != 1 || files[0].NextSegment == 0 {
		t.Fatalf("inner registry = %+v, want its session read", files)
	}
	e.enable(proxytest.WithProxy)
	e.sandbox.RevokeProject(inner, "")
	e.sentSegments()
	return e, outer, inner, path, files[0], atOuter
}

func TestTheEntriesOfAProjectWhoseGrantIsRevokedLeaveAndTheProjectAboveGoesOnFromTheirCursors(t *testing.T) {
	for _, settle := range registrySettles {
		t.Run(settle.name, func(t *testing.T) {
			e, outer, inner, path, read, atOuter := innerRevokedWithItsEntry(t)
			unsent := e.sandbox.SeedSegment("inner-unsent", proxytest.ProjectIDHash(inner), time.Now())

			if err := settle.run(e, outer); err != nil {
				t.Fatal(err)
			}

			if got := e.registeredPaths(inner); len(got) != 0 {
				t.Errorf("inner registry = %q, want nothing", got)
			}
			if got := e.registeredPaths(outer); !slices.Contains(got, atOuter) {
				t.Errorf("outer registry = %q, want its own %s still in it", got, atOuter)
			}
			if got := e.registeredPaths(outer); settle.walks && !slices.Contains(got, path) {
				t.Errorf("outer registry after its walk = %q, want %s in it", got, path)
			}
			if !slices.ContainsFunc(e.sandbox.Records(), func(r proxytest.Record) bool { return r.ID == unsent }) {
				t.Errorf("the inner project's record %s not uploaded yet was deleted", unsent)
			}
			if got := deletionHashes(t, e); len(got) != 0 {
				t.Errorf("deletions requested for %q, want none", got)
			}

			e.sessionStartedIn(inner)
			e.machine().SessionProgressed(t.Context(), inner, lifecycle.HookInput{SessionID: "s-inner", SessionPath: path, Cwd: inner, HookEvent: "Stop"})
			var taken []proxytest.RegisteredFile
			for _, f := range e.registeredFiles(outer) {
				if f.Path == path {
					taken = append(taken, f)
				}
			}
			if len(taken) != 1 || taken[0].NextSegment != read.NextSegment {
				t.Fatalf("outer entry of the inner session = %+v, want one on from %+v", taken, read)
			}
			appendLine(t, path, `{"type":"user","message":{"id":"s-inner-2"}}`)
			e.machine().ReadSessionFiles(t.Context(), outer, discardIO())
			if got := e.sentSegments(); !slices.Equal(got["s-inner/main"], []int{read.NextSegment}) {
				t.Errorf("segments sent after = %v, want index %d alone for s-inner", got, read.NextSegment)
			}
		})
	}
}

func TestARegistryIsNotRemovedWhenTheRoutingTableCannotBeRead(t *testing.T) {
	for _, settle := range registrySettles {
		t.Run(settle.name, func(t *testing.T) {
			e, outer, inner, path, _, atOuter := innerRevokedWithItsEntry(t)
			if err := os.WriteFile(e.layout().RoutingTable(), []byte("not json"), 0o600); err != nil {
				t.Fatal(err)
			}

			_ = settle.run(e, outer)

			if got := e.registeredPaths(inner); !slices.Equal(got, []string{path}) {
				t.Errorf("inner registry = %q, want %s still in it", got, path)
			}
			if got := e.registeredPaths(outer); !slices.Equal(got, []string{atOuter}) {
				t.Errorf("outer registry = %q, want %s still in it", got, atOuter)
			}
		})
	}
}

func TestTheEntriesOfAProjectEnabledAgainAfterItWasDisabledStay(t *testing.T) {
	for _, settle := range registrySettles {
		t.Run(settle.name, func(t *testing.T) {
			e := newEnv(t)
			e.startProxy()
			root := e.canonicalRoot()
			e.enable(proxytest.WithProxy)
			if err := e.machine().Disable(t.Context(), root, false, e.io()); err != nil {
				t.Fatal(err)
			}
			e.enable(proxytest.WithProxy)
			path := e.putSessionFile("-work-sample/again.jsonl", firstLine)
			e.registerFile(root, path, "")

			if err := settle.run(e, root); err != nil {
				t.Fatal(err)
			}

			if got := e.registeredPaths(root); !slices.Contains(got, path) {
				t.Errorf("registry = %q, want %s still in it", got, path)
			}
		})
	}
}
