package lifecycle_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/PublicAI01/trajector-cli/internal/follow/discover"
	"github.com/PublicAI01/trajector-cli/internal/harness/proxytest"
)

func TestASessionInADirectoryEnabledBeforeItsFileIsWrittenIsReadForThatDirectoryAlone(t *testing.T) {
	proxytest.RequireSessionSources(t)
	for _, tc := range []struct {
		name string
		// beforeTheFile runs once the directory is enabled and Claude Code
		// made the directory of the session file, but not the file.
		beforeTheFile func(e *env, outer, inner, path string)
	}{
		{"a hook before the file is written", func(e *env, _, inner, path string) {
			e.hookIn(inner, inner, path)
		}},
		{"a reading and then a hook before the file is written", func(e *env, outer, inner, path string) {
			e.machine().ReadSessionFiles(e.t.Context(), outer, discardIO())
			e.hookIn(inner, inner, path)
		}},
		{"a hook and then a reading before the file is written", func(e *env, outer, inner, path string) {
			e.hookIn(inner, inner, path)
			e.machine().ReadSessionFiles(e.t.Context(), outer, discardIO())
		}},
		{"a reading and no hook before the file is written", func(e *env, outer, _, _ string) {
			e.machine().ReadSessionFiles(e.t.Context(), outer, discardIO())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.aProxylessTarget()
			e.enableProject()
			e.injectWithoutBaseURL()
			outer, inner := e.canonicalRoot(), e.below("worktrees/wt1")
			path := filepath.Join(e.sessionFilesRoot(), discover.Encode(inner), nestedSession+".jsonl")
			e.sessionStartedIn(inner)
			e.hookIn(inner, inner, path)
			e.grantRoot(inner, "tok-inner")
			proxytest.ProjectSettings(t, inner).Inject(e.deps.ExecPath, "")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			tc.beforeTheFile(e, outer, inner, path)
			e.putSessionFile(discover.Encode(inner)+"/"+nestedSession+".jsonl", "")

			var sent []int
			var ids []string
			for _, id := range []string{"m-0", "m-1"} {
				appendLine(t, path, `{"type":"assistant","sessionId":"`+nestedSession+`","message":{"id":"`+id+`","role":"assistant"}}`)
				e.hookIn(inner, inner, path)
				for _, dir := range []string{outer, inner} {
					e.machine().ReadSessionFiles(t.Context(), dir, discardIO())
					for _, rec := range e.takeRecords() {
						if rec.Kind == "segment" {
							seg := parseSentSegment(t, rec.Raw)
							sent = append(sent, seg.Index)
							ids = append(ids, seg.IDs...)
						}
					}
				}
			}

			if !slices.Equal(sent, []int{0, 1}) || !slices.Equal(ids, []string{"m-0", "m-1"}) {
				t.Errorf("sent indexes %v with lines %v, want each line once, under indexes 0 and 1", sent, ids)
			}
			if at, below := e.registeredPaths(outer), e.registeredPaths(inner); len(at) != 0 || !slices.Equal(below, []string{path}) {
				t.Errorf("registries = %q in the project above and %q in the directory's own, want only %s in its own", at, below, path)
			}
		})
	}
}
