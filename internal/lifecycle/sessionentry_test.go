package lifecycle_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/harness/proxytest"
	"github.com/PublicAI01/trajector-cli/internal/lifecycle"
)

func TestAHookMarksReportsAndEndsTheSessionInTheProjectWhoseEntryStands(t *testing.T) {
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	trajector := proxytest.InstalledTrajector(t, e.deps.Home)
	e.deps.ExecPath = trajector.Path()
	e.enableProject()
	root := e.canonicalRoot()
	other := proxytest.CanonicalRoot(t, t.TempDir())
	e.grantRoot(other, "tok-other")
	path := e.nestedSessionFile()
	e.registerFile(root, path, "")
	e.sessionStartedIn(root)

	e.hookIn(other, other, path)

	if files := e.registeredFiles(root); len(files) != 1 || files[0].PID != os.Getppid() || files[0].LastEvent == "" {
		t.Errorf("entry where it stands = %+v, want it hot", files)
	}
	if got := e.registeredPaths(other); len(got) != 0 {
		t.Errorf("registry of the root the session went into = %q, want nothing", got)
	}
	if args, _ := trajector.AwaitRun(10 * time.Second); args != "hook read "+root {
		t.Errorf("the spawned reader ran %q, want it to read %s", args, root)
	}

	e.machine().SessionEnded(t.Context(), other, lifecycle.HookInput{SessionID: nestedSession, SessionPath: path, Cwd: other, HookEvent: "SessionEnd"})

	if files := e.registeredFiles(root); len(files) != 1 || files[0].PID != 0 || files[0].LastEvent != "" {
		t.Errorf("entry where it stands after the session ended = %+v, want it cold", files)
	}
}

// aSessionThatWentIntoAnotherRoot is a session file registered in the
// project at the root, whose session was started there and is now in
// another enabled root, without its file. It returns the other root and
// the file's path.
func (e *env) aSessionThatWentIntoAnotherRoot(content string) (other, path string) {
	e.t.Helper()
	e.aProxylessTarget()
	e.enableProject()
	e.injectWithoutBaseURL()
	other = proxytest.CanonicalRoot(e.t, e.t.TempDir())
	e.grantRoot(other, "tok-other")
	path = e.putSessionFile("-work-sample/"+nestedSession+".jsonl", content)
	e.registerFile(e.canonicalRoot(), path, "")
	e.sessionStartedIn(e.canonicalRoot())
	return other, path
}

func (e *env) turnEndedIn(dir, path string) lifecycle.Progressed {
	e.t.Helper()
	return e.machine().SessionProgressed(e.t.Context(), dir, lifecycle.HookInput{
		SessionID: nestedSession, SessionPath: path, Cwd: dir, HookEvent: "Stop",
	})
}

func TestAHookTellsASessionWhoseEntryStandsInAnotherProjectThatNothingIsRecordedOnce(t *testing.T) {
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	other, path := e.aSessionThatWentIntoAnotherRoot("")
	e.sandbox.Pause(proxytest.PauseSignedOut)

	if got := e.turnEndedIn(other, path); !got.NothingRecorded {
		t.Errorf("first turn = %+v, want the session told that nothing is recorded", got)
	}
	if got := e.turnEndedIn(other, path); got.NothingRecorded {
		t.Errorf("second turn = %+v, want nothing told again", got)
	}
}

func TestAHookTellsASessionWhoseEntryStandsInAnotherProjectThatItsReasoningHoldsNoText(t *testing.T) {
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	empty := `{"type":"assistant","entrypoint":"cli","message":{"id":"m-%d","role":"assistant","content":[{"type":"thinking","thinking":"","signature":"sig"}]}}`
	other, path := e.aSessionThatWentIntoAnotherRoot(fmt.Sprintf(empty, 1) + "\n" + fmt.Sprintf(empty, 2) + "\n")
	e.machine().ReadSessionFiles(t.Context(), e.project, discardIO())

	if got := e.turnEndedIn(other, path); !got.NoReasoning || got.Surface != lifecycle.SurfaceCLI {
		t.Errorf("turn = %+v, want the session told its reasoning holds no text, started from the command line", got)
	}
}
