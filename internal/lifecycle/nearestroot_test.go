package lifecycle_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/harness/fakeplatform"
	"github.com/PublicAI01/trajector-cli/internal/harness/proxytest"
	"github.com/PublicAI01/trajector-cli/internal/lifecycle"
	"github.com/PublicAI01/trajector-cli/internal/proxylife"
)

const nestedSession = "0f1e2d3c-2222-4bbb-8bbb-000000000002"

// below makes the directory rel below the project root and returns it.
func (e *env) below(rel string) string {
	e.t.Helper()
	dir := filepath.Join(e.canonicalRoot(), filepath.FromSlash(rel))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		e.t.Fatal(err)
	}
	return dir
}

// grantRoot enables root under a token of its own.
func (e *env) grantRoot(root, token string) {
	e.t.Helper()
	e.sandbox.GrantProject(proxytest.Grant{
		Token:         token,
		ProjectIDHash: proxytest.ProjectIDHash(root),
		RootPath:      root,
		Upstream:      "https://api.anthropic.com",
	})
}

// sessionStartedIn sets the directory Claude Code names as the one the
// session was started in, for every hook that runs after.
func (e *env) sessionStartedIn(dir string) {
	e.environ[lifecycle.ProjectDirEnv] = dir
}

// nestedSessionFile puts an empty session file and returns its path.
func (e *env) nestedSessionFile() string {
	e.t.Helper()
	return e.putSessionFile("-work-sample/"+nestedSession+".jsonl", "")
}

// hookIn runs the hook at the end of a turn, from a process in
// processDir, with cwd as the session's current directory.
func (e *env) hookIn(processDir, cwd, path string) {
	e.t.Helper()
	e.machine().SessionProgressed(e.t.Context(), processDir, lifecycle.HookInput{
		SessionID:   nestedSession,
		SessionPath: path,
		Cwd:         cwd,
		HookEvent:   "Stop",
	})
}

func TestAHookRegistersASessionWhoseDirectoryIsBelowTheRoot(t *testing.T) {
	proxytest.RequireSessionSources(t)
	for _, tc := range []struct {
		name                     string
		started, cwd, processDir string
		wantSubpath              string
	}{
		{"started at the root, now in a worktree", "", ".claude/worktrees/wt1", ".claude/worktrees/wt1", ".claude/worktrees/wt1"},
		{"started at the root, now in a subdirectory", "", "sub", "sub", "sub"},
		{"started at the root, its hook process at the root", "", ".claude/worktrees/wt1", "", ".claude/worktrees/wt1"},
		{"started in a worktree", ".claude/worktrees/wt1", ".claude/worktrees/wt1", ".claude/worktrees/wt1", ".claude/worktrees/wt1"},
		{"started in a subdirectory", "sub", "sub", "sub", "sub"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.aProxylessTarget()
			e.gitProject()
			e.gitCommit("main.go", "package main\n")
			root := e.canonicalRoot()
			e.sessionStartedIn(e.below(tc.started))
			cwd, processDir := e.below(tc.cwd), e.below(tc.processDir)
			path := e.nestedSessionFile()

			e.hookIn(processDir, cwd, path)

			files := e.registeredFiles(root)
			if len(files) != 1 || files[0].Path != path || files[0].Subpath != tc.wantSubpath {
				t.Fatalf("registry = %+v, want %s once, at subpath %q", files, path, tc.wantSubpath)
			}
			if files[0].PID != os.Getppid() || files[0].LastEvent == "" {
				t.Errorf("entry = %+v, want it hot", files[0])
			}
			e.machine().SessionEnded(t.Context(), processDir, lifecycle.HookInput{
				SessionID: nestedSession, SessionPath: path, Cwd: cwd, HookEvent: "SessionEnd",
			})
			if got := e.observations(); len(got) != 1 || got[0].Capture.ProjectSubpath != tc.wantSubpath {
				t.Errorf("observations = %+v, want the repository observed once, at subpath %q", got, tc.wantSubpath)
			}
		})
	}
}

func TestAHookWithoutTheStartDirectoryAsksWithTheCurrentDirectoryAndWithoutThatWithItsOwn(t *testing.T) {
	proxytest.RequireSessionSources(t)
	for _, tc := range []struct {
		name, started, cwd, processDir string
	}{
		{"the current directory", "", "sub", "elsewhere"},
		{"the hook process's directory", "", "", "sub"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.aProxylessTarget()
			e.enableProject()
			elsewhere := proxytest.CanonicalRoot(t, t.TempDir())
			dir := func(rel string) string {
				switch rel {
				case "":
					return ""
				case "elsewhere":
					return elsewhere
				}
				return e.below(rel)
			}
			if tc.started != "" {
				e.sessionStartedIn(dir(tc.started))
			}
			path := e.nestedSessionFile()

			e.hookIn(dir(tc.processDir), dir(tc.cwd), path)

			if got := e.registeredPaths(e.canonicalRoot()); !slices.Equal(got, []string{path}) {
				t.Errorf("registry = %q, want %s", got, path)
			}
		})
	}
}

func TestASessionStartedWhereNoRootIsEnabledBelongsToNoProjectAfterItGoesIntoOne(t *testing.T) {
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	e.aProxylessTarget()
	e.enableProject()
	e.deps.Spawn = proxylife.RecordStartsIn(e.deps.Layout.ProxyLog())
	elsewhere := proxytest.CanonicalRoot(t, t.TempDir())
	e.sessionStartedIn(elsewhere)
	sub := e.below("sub")
	path := e.nestedSessionFile()

	e.hookIn(sub, sub, path)
	e.machine().SessionEnded(t.Context(), sub, lifecycle.HookInput{SessionID: nestedSession, SessionPath: path, Cwd: sub, HookEvent: "SessionEnd"})

	if got := e.registeredPaths(e.canonicalRoot()); len(got) != 0 {
		t.Errorf("registry = %q, want nothing", got)
	}
	starts, _ := proxylife.LoggedStarts(e.deps.Layout.ProxyLog())
	for _, s := range starts {
		if s.Command == "hook" {
			t.Errorf("starts = %v, want no reader started", starts)
		}
	}
}

func TestAHookStartedAtAnOuterRootKeepsTheSessionThereInAnInnerEnabledDirectory(t *testing.T) {
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	e.aProxylessTarget()
	e.enableProject()
	outer, inner := e.canonicalRoot(), e.below("inner")
	e.grantRoot(inner, "tok-inner")
	e.sessionStartedIn(outer)
	path := e.nestedSessionFile()

	e.hookIn(inner, inner, path)

	if got := e.registeredPaths(outer); !slices.Equal(got, []string{path}) {
		t.Errorf("outer registry = %q, want %s", got, path)
	}
	if got := e.registeredPaths(inner); len(got) != 0 {
		t.Errorf("inner registry = %q, want nothing", got)
	}
}

func TestAHookStartedInAnInnerEnabledDirectoryRegistersThereUntilItsGrantIsRevoked(t *testing.T) {
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	e.aProxylessTarget()
	e.enableProject()
	outer, inner := e.canonicalRoot(), e.below("inner")
	e.grantRoot(inner, "tok-inner")
	e.sessionStartedIn(inner)
	path := e.nestedSessionFile()

	e.hookIn(inner, inner, path)
	if got := e.registeredPaths(inner); !slices.Equal(got, []string{path}) {
		t.Fatalf("inner registry = %q, want %s", got, path)
	}
	if got := e.registeredPaths(outer); len(got) != 0 {
		t.Fatalf("outer registry = %q, want nothing", got)
	}

	e.sandbox.RevokeProject(inner, "")
	later := e.putSessionFile("-work-sample/0f1e2d3c-3333-4ccc-8ccc-000000000003.jsonl", "")
	e.hookIn(inner, inner, later)

	if got := e.registeredPaths(outer); !slices.Equal(got, []string{later}) {
		t.Errorf("outer registry after the inner grant was revoked = %q, want %s", got, later)
	}
}

func TestAHookOfASessionThatLeftItsRootForAnotherEnabledRootRegistersItThere(t *testing.T) {
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	e.aProxylessTarget()
	e.enableProject()
	root := e.canonicalRoot()
	other := proxytest.CanonicalRoot(t, t.TempDir())
	e.grantRoot(other, "tok-other")
	e.sessionStartedIn(root)
	path := e.nestedSessionFile()

	e.hookIn(other, other, path)

	if got := e.registeredPaths(other); !slices.Equal(got, []string{path}) {
		t.Errorf("registry of the root the session moved to = %q, want %s", got, path)
	}
	if got := e.registeredPaths(root); len(got) != 0 {
		t.Errorf("registry of the root it was started at = %q, want nothing", got)
	}
}

func TestAHookOfASessionThatLeftItsRootForNoEnabledRootKeepsItInTheRootItWasStartedAt(t *testing.T) {
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	e.aProxylessTarget()
	e.enableProject()
	root := e.canonicalRoot()
	outside := proxytest.CanonicalRoot(t, t.TempDir())
	e.sessionStartedIn(root)
	path := e.nestedSessionFile()

	e.hookIn(outside, outside, path)

	if got := e.registeredPaths(root); !slices.Equal(got, []string{path}) {
		t.Errorf("registry = %q, want %s", got, path)
	}
	if got := e.registeredPaths(outside); len(got) != 0 {
		t.Errorf("registry of the directory outside = %q, want nothing", got)
	}
}

func TestAHookStartsTheReaderForTheRootTheSessionBelongsTo(t *testing.T) {
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	trajector := proxytest.InstalledTrajector(t, e.deps.Home)
	e.deps.ExecPath = trajector.Path()
	e.enableProject()
	e.sessionStartedIn(e.canonicalRoot())
	wt := e.below(".claude/worktrees/wt1")
	path := e.nestedSessionFile()

	e.machine().SessionEnded(t.Context(), wt, lifecycle.HookInput{SessionPath: path, Cwd: wt})

	if args, exit := trajector.AwaitRun(10 * time.Second); args != "hook read "+e.canonicalRoot() || exit != 0 {
		t.Errorf("the spawned reader ran %q and exited %d, want it to read %s", args, exit, e.canonicalRoot())
	}
}

func TestTheHooksOfAnOuterAndAnInnerProjectLeaveOneEntryForASessionFile(t *testing.T) {
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	e.aProxylessTarget()
	e.enableProject()
	outer, inner := e.canonicalRoot(), e.below("inner")
	e.grantRoot(inner, "tok-inner")
	e.sessionStartedIn(inner)
	path := e.nestedSessionFile()

	e.hookIn(inner, inner, path)
	e.hookIn(inner, inner, path)

	if got := e.registeredPaths(inner); !slices.Equal(got, []string{path}) {
		t.Errorf("inner registry = %q, want %s once", got, path)
	}
	if got := e.registeredPaths(outer); len(got) != 0 {
		t.Errorf("outer registry = %q, want nothing", got)
	}
}

func TestAHookMakesNoEntryForASessionFileAnotherProjectHasAnEntryOf(t *testing.T) {
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	e.aProxylessTarget()
	e.enableProject()
	outer, inner := e.canonicalRoot(), e.below("inner")
	e.grantRoot(inner, "tok-inner")
	path := e.nestedSessionFile()
	e.registerFile(outer, path, "inner")
	e.sessionStartedIn(inner)

	e.hookIn(inner, inner, path)

	if got := e.registeredPaths(inner); len(got) != 0 {
		t.Errorf("inner registry = %q, want nothing while the outer entry stands", got)
	}
	if got := e.registeredPaths(outer); !slices.Equal(got, []string{path}) {
		t.Errorf("outer registry = %q, want its entry as it was", got)
	}
}

func TestStatusDoctorAndDisableBelowARootActOnThatRootAndNameIt(t *testing.T) {
	e := newEnv(t)
	e.startProxy()
	e.enable(proxytest.WithProxy)
	root, sub := e.canonicalRoot(), e.below("sub/deeper")
	named := "This directory is part of the project at " + root + "."

	e.stdout.Reset()
	if _, err := e.machine().Status(t.Context(), sub, e.io()); err != nil {
		t.Fatal(err)
	}
	if out := e.stdout.String(); !strings.Contains(out, "Project "+root) || !strings.Contains(out, "Contributing") {
		t.Errorf("status below the root = %q, want the root named and contributing", out)
	}

	e.stdout.Reset()
	if _, err := e.machine().Doctor(t.Context(), sub, e.io()); err != nil {
		t.Fatal(err)
	}
	if out := e.stdout.String(); !strings.Contains(out, named) {
		t.Errorf("doctor below the root = %q, want %q", out, named)
	}

	e.stdout.Reset()
	if err := e.machine().Disable(t.Context(), sub, false, e.io()); err != nil {
		t.Fatal(err)
	}
	if out := e.stdout.String(); !strings.Contains(out, named) || !strings.Contains(out, "Project token revoked") {
		t.Errorf("disable below the root = %q, want %q and the root's token revoked", out, named)
	}
	if _, ok := e.sandbox.ActiveGrant(root); ok {
		t.Error("the root's grant still stands after disable below it")
	}
}

func TestDoctorAndDisableAtTheRootDoNotSayWhichProjectTheDirectoryIsPartOf(t *testing.T) {
	e := newEnv(t)
	e.startProxy()
	e.enable(proxytest.WithProxy)

	e.stdout.Reset()
	if _, err := e.machine().Doctor(t.Context(), e.project, e.io()); err != nil {
		t.Fatal(err)
	}
	if err := e.machine().Disable(t.Context(), e.project, false, e.io()); err != nil {
		t.Fatal(err)
	}
	if out := e.stdout.String(); strings.Contains(out, "This directory is") {
		t.Errorf("doctor and disable at the root = %q, want no sentence about the directory", out)
	}
}

func TestEnableAndDisableInAnInnerDirectorySayWhichProjectCoversItAfterwards(t *testing.T) {
	e := newEnv(t)
	e.startProxy()
	e.enable(proxytest.WithProxy)
	outer, inner := e.canonicalRoot(), e.below("inner")
	stillOuter := "This directory is still part of the enabled project at " + outer + ", which records the sessions here. To disable that project as well, run `trajector disable` in " + outer + "."

	e.stdout.Reset()
	if err := e.machine().Enable(t.Context(), inner, choices(proxytest.WithProxy), e.io()); err != nil {
		t.Fatalf("enable: %v\nstdout: %s", err, e.stdout)
	}
	if want := "This directory is inside the enabled project at " + outer + ". Sessions started here from now on belong to this project."; !strings.Contains(e.stdout.String(), want) {
		t.Errorf("enable inside an enabled project = %q, want %q", e.stdout, want)
	}
	if _, ok := e.sandbox.ActiveGrant(inner); !ok {
		t.Fatal("enable below an enabled root made no project of its own")
	}

	e.stdout.Reset()
	if err := e.machine().Disable(t.Context(), inner, false, e.io()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.stdout.String(), stillOuter) {
		t.Errorf("disable of the inner project = %q, want %q", e.stdout, stillOuter)
	}
	if _, ok := e.sandbox.ActiveGrant(outer); !ok {
		t.Fatal("disable of the inner project revoked the outer one")
	}

	e.stdout.Reset()
	if err := e.machine().Disable(t.Context(), inner, false, e.io()); err != nil {
		t.Fatal(err)
	}
	if out := e.stdout.String(); !strings.Contains(out, "This project is not enabled; nothing to do.") || !strings.Contains(out, stillOuter) {
		t.Errorf("disable again = %q, want nothing to do and %q", out, stillOuter)
	}
	if _, ok := e.sandbox.ActiveGrant(outer); !ok {
		t.Error("disable again in the inner root revoked the outer project")
	}

	e.service.Stub("POST", "/v1/data-deletions", fakeplatform.JSON(202, map[string]any{}))
	if err := e.machine().Disable(t.Context(), inner, true, e.io()); err != nil {
		t.Fatalf("disable --purge again: %v", err)
	}
	if got := lastDeletionHash(t, e); got != proxytest.ProjectIDHash(inner) {
		t.Errorf("deletion requested for %q, want the inner project %q", got, proxytest.ProjectIDHash(inner))
	}
	if _, ok := e.sandbox.ActiveGrant(outer); !ok {
		t.Error("disable --purge in the inner root revoked the outer project")
	}
}
