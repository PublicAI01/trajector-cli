package lifecycle_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/PublicAI01/trajector-cli/internal/apiproxy"
	"github.com/PublicAI01/trajector-cli/internal/harness/proxytest"
	"github.com/PublicAI01/trajector-cli/internal/lifecycle"
	"github.com/PublicAI01/trajector-cli/internal/proxylife"
)

// dropBaseURLByHand takes the base URL out of an injection that routes
// through the proxy and leaves every hook where it stands, as a user
// editing the settings file would.
func (e *env) dropBaseURLByHand() {
	e.t.Helper()
	file := e.projectSettings()
	var settings map[string]any
	if err := json.Unmarshal([]byte(file.Contents()), &settings); err != nil {
		e.t.Fatal(err)
	}
	delete(settings, "env")
	data, err := json.Marshal(settings)
	if err != nil {
		e.t.Fatal(err)
	}
	file.Put(string(data))
}

func TestBothReadersReadAProjectWhoseBaseURLWasRemovedByHandAlike(t *testing.T) {
	proxytest.RequireSessionSources(t)
	stored := func(t *testing.T, resident bool) int {
		t.Helper()
		e := newEnv(t)
		e.aProxylessTarget()
		e.enableProject()
		e.injectWithProxy()
		e.dropBaseURLByHand()
		if st := e.status(); !st.Enabled || st.Injected || !st.Hooks.Complete() {
			t.Fatalf("status = enabled %v, injected %v, hooks %v; want a standing grant, no injection, every hook", st.Enabled, st.Injected, st.Hooks)
		}
		main := e.putSessionFile("-work-sample/0f1e2d3c.jsonl", `{"type":"assistant","message":{"id":"m1"}}`+"\n")
		e.registerFile(e.canonicalRoot(), main, "")

		if resident {
			servedProxy(t, e)
			e.machine().SessionProgressed(t.Context(), e.project, lifecycle.HookInput{SessionPath: main, Cwd: e.project, HookEvent: "Stop"})
		} else {
			e.machine().ReadSessionFiles(t.Context(), e.project, discardIO())
		}
		return len(e.storedRecords())
	}

	oneShot := stored(t, false)
	resident := stored(t, true)

	if oneShot != resident {
		t.Errorf("records stored: one-shot reader %d, resident process %d; want the two readers to decide alike", oneShot, resident)
	}
	if oneShot == 0 || resident == 0 {
		t.Errorf("records stored: one-shot reader %d, resident process %d; want both to read a project whose grant stands", oneShot, resident)
	}
}

// readerRunsHere starts the one-shot reader a hook or a command asks
// for inside the test, and no other process.
func (e *env) readerRunsHere() proxylife.Starter {
	return func(ctx context.Context, _ string, args []string, _ string) (int, error) {
		if len(args) == 3 && args[0] == "hook" && args[1] == "read" {
			e.machine().ReadSessionFiles(ctx, args[2], discardIO())
			return 0, nil
		}
		return 0, errors.New("no process starts here")
	}
}

func TestDoctorReadsWhatItAsksForInAProjectWhoseShapeHookWasRemovedByHand(t *testing.T) {
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	e.aProxylessTarget()
	e.enableProject()
	e.injectWithoutBaseURL()
	e.dropHook(proxytest.EnsureProxyMarker)
	if st := e.status(); !st.Enabled || st.Injected {
		t.Fatalf("status = enabled %v, injected %v; want a standing grant and no injection", st.Enabled, st.Injected)
	}
	e.registeredButNeverRead()
	e.deps.Spawn = e.readerRunsHere()

	_, out := e.doctor()

	if !strings.Contains(out, "fixed: asked for the lines left to read in 1 session file(s) of this project to be read") {
		t.Fatalf("doctor = %q, want the never-read session asked for", out)
	}
	if got := len(e.storedRecords()); got == 0 {
		t.Errorf("records stored = 0 after doctor reported the session asked for, want the reader it started to have read it")
	}
	if !strings.Contains(out, "The project is still enabled: its session files may still be read and uploaded.") {
		t.Errorf("doctor = %q, want the user told what still reads this project", out)
	}
}

// reportProgress posts one progress report to the served proxy, as a
// hook of any project may, and returns the status it answered.
func (e *env) reportProgress(ev apiproxy.Progress) int {
	e.t.Helper()
	body, err := json.Marshal(ev)
	if err != nil {
		e.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(e.t.Context(), http.MethodPost, "http://"+e.deps.ProxyAddr+apiproxy.ProgressPath, bytes.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	proxytest.Authorize(req, e.deps.Layout)
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestNeitherReaderReadsAProjectWithNoStandingGrant(t *testing.T) {
	proxytest.RequireSessionSources(t)
	for _, tc := range []struct {
		name    string
		revoked bool
	}{
		{"never enabled", false},
		{"revoked", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.aProxylessTarget()
			root := e.canonicalRoot()
			if tc.revoked {
				e.enableProject()
				e.injectWithProxy()
				e.sandbox.RevokeProject(root, "")
			}
			main := e.putSessionFile("-work-sample/0f1e2d3c.jsonl", `{"type":"assistant","message":{"id":"m1"}}`+"\n")
			e.registerFile(root, main, "")

			e.machine().ReadSessionFiles(t.Context(), e.project, discardIO())
			if got := len(e.storedRecords()); got != 0 {
				t.Errorf("records stored by the one-shot reader = %d, want none", got)
			}

			servedProxy(t, e)
			if status := e.reportProgress(apiproxy.Progress{ProjectIDHash: proxytest.ProjectIDHash(root), Path: main}); status != http.StatusNotFound {
				t.Errorf("progress = %d, want 404", status)
			}
			if got := len(e.storedRecords()); got != 0 {
				t.Errorf("records stored by the resident process = %d, want none", got)
			}
		})
	}
}
