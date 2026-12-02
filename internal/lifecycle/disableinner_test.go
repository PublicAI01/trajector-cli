package lifecycle_test

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/harness/fakeplatform"
	"github.com/PublicAI01/trajector-cli/internal/harness/proxytest"
)

// deletionHashes is the project hash of every deletion request the
// service received, in order.
func deletionHashes(t *testing.T, e *env) []string {
	t.Helper()
	var hashes []string
	for _, req := range e.service.Requests() {
		if req.URL != "/v1/data-deletions" {
			continue
		}
		var body map[string]string
		if err := json.Unmarshal(req.Body, &body); err != nil {
			t.Fatal(err)
		}
		hashes = append(hashes, body["project_id_hash"])
	}
	return hashes
}

// lastDeletionHash is the project hash of the last deletion request
// the service received.
func lastDeletionHash(t *testing.T, e *env) string {
	t.Helper()
	hashes := deletionHashes(t, e)
	if len(hashes) == 0 {
		t.Fatal("no deletion request was sent")
	}
	return hashes[len(hashes)-1]
}

// deletionFailsOnce has the service fail the next deletion request for
// a while, and take the one after.
func deletionFailsOnce(e *env) {
	e.service.Stub("POST", "/v1/data-deletions", fakeplatform.JSON(503, map[string]any{"error": "unavailable"}))
	e.service.Stub("POST", "/v1/data-deletions", fakeplatform.JSON(202, map[string]any{}))
}

// outerAndInner enables the project root and a directory inside it as a
// project of its own, and gives the outer project an entry and a record
// not uploaded yet. It returns the outer root, the inner root, the
// outer entry's path and the record's id.
func outerAndInner(t *testing.T) (e *env, outer, inner, path, record string) {
	t.Helper()
	proxytest.RequireSessionSources(t)
	e = newEnv(t)
	e.startProxy()
	e.enable(proxytest.WithProxy)
	outer, inner = e.canonicalRoot(), e.below("inner")
	if err := e.machine().Enable(t.Context(), inner, choices(proxytest.WithProxy), e.io()); err != nil {
		t.Fatalf("enable inner: %v\nstdout: %s", err, e.stdout)
	}
	path = e.putSessionFile("-work-sample/outer.jsonl", firstLine)
	e.registerFile(outer, path, "")
	record = e.sandbox.SeedSegment("outer-session", proxytest.ProjectIDHash(outer), time.Now())
	return e, outer, inner, path, record
}

// assertOuterUntouched fails unless the outer project still stands with
// its entry and its record.
func assertOuterUntouched(t *testing.T, e *env, outer, path, record string) {
	t.Helper()
	if _, ok := e.sandbox.ActiveGrant(outer); !ok {
		t.Error("the outer project's grant was revoked")
	}
	if got := e.registeredPaths(outer); !slices.Contains(got, path) {
		t.Errorf("outer registry = %q, want %s still in it", got, path)
	}
	if !slices.ContainsFunc(e.sandbox.Records(), func(r proxytest.Record) bool { return r.ID == record }) {
		t.Errorf("the outer project's record %s not uploaded yet was deleted", record)
	}
}

func TestDisableWithPurgeRetriedBelowARootAsksDeletionForThatRoot(t *testing.T) {
	e := newEnv(t)
	e.startProxy()
	e.enable(proxytest.WithProxy)
	root, sub := e.canonicalRoot(), e.below("sub")
	deletionFailsOnce(e)
	if err := e.machine().Disable(t.Context(), sub, true, e.io()); err == nil {
		t.Fatal("disable --purge with the service unavailable succeeded")
	}

	if err := e.machine().Disable(t.Context(), sub, true, e.io()); err != nil {
		t.Fatalf("disable --purge retried: %v", err)
	}

	if got := deletionHashes(t, e); slices.Contains(got, proxytest.ProjectIDHash(sub)) || got[len(got)-1] != proxytest.ProjectIDHash(root) {
		t.Errorf("deletions requested for %q, want the last for the root %q and none for the directory below it", got, proxytest.ProjectIDHash(root))
	}
}

func TestDisableWithPurgeRetriedInOrBelowAnInnerRootAsksDeletionForTheInnerProjectOnly(t *testing.T) {
	for _, rel := range []string{"", "sub"} {
		t.Run("inner/"+rel, func(t *testing.T) {
			e, outer, inner, path, record := outerAndInner(t)
			dir := e.below(filepath.Join("inner", rel))
			deletionFailsOnce(e)
			if err := e.machine().Disable(t.Context(), dir, true, e.io()); err == nil {
				t.Fatal("disable --purge with the service unavailable succeeded")
			}

			e.stdout.Reset()
			if err := e.machine().Disable(t.Context(), dir, true, e.io()); err != nil {
				t.Fatalf("disable --purge retried: %v", err)
			}

			if got := deletionHashes(t, e); slices.Contains(got, proxytest.ProjectIDHash(outer)) || got[len(got)-1] != proxytest.ProjectIDHash(inner) {
				t.Errorf("deletions requested for %q, want the last for the inner project %q and none for the outer", got, proxytest.ProjectIDHash(inner))
			}
			out := e.stdout.String()
			if named := "This directory is part of the project at " + inner + "."; rel != "" && !strings.Contains(out, named) {
				t.Errorf("disable retried = %q, want %q", out, named)
			}
			if still := "run `trajector disable` in " + outer + "."; !strings.Contains(out, still) {
				t.Errorf("disable retried = %q, want the outer project named with %q", out, still)
			}
			assertOuterUntouched(t, e, outer, path, record)
		})
	}
}

func TestADisableInOrBelowAnInnerRootCutShortAfterItsTokenIsRevokedIsCompletedThereAndLeavesTheOuterProject(t *testing.T) {
	for _, rel := range []string{"", "sub"} {
		t.Run("inner/"+rel, func(t *testing.T) {
			e, outer, inner, path, record := outerAndInner(t)
			dir := e.below(filepath.Join("inner", rel))
			innerRecord := e.sandbox.SeedSegment("inner-session", proxytest.ProjectIDHash(inner), time.Now())
			blocked := filepath.Join(e.layout().FollowDir(), proxytest.ProjectIDHash(inner)+".json")
			if err := os.RemoveAll(blocked); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(blocked, "in-the-way"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := e.machine().Disable(t.Context(), dir, false, e.io()); err == nil {
				t.Fatal("disable with the inner registry in the way succeeded")
			}
			if _, ok := e.sandbox.ActiveGrant(inner); ok {
				t.Fatal("the interrupted disable did not revoke the inner token first")
			}
			if err := os.RemoveAll(blocked); err != nil {
				t.Fatal(err)
			}

			if err := e.machine().Disable(t.Context(), dir, false, e.io()); err != nil {
				t.Fatalf("disable rerun: %v", err)
			}

			if _, err := os.Stat(blocked); !os.IsNotExist(err) {
				t.Errorf("inner registry after the rerun: %v, want it gone", err)
			}
			if slices.ContainsFunc(e.sandbox.Records(), func(r proxytest.Record) bool { return r.ID == innerRecord }) {
				t.Errorf("the inner project's record %s not uploaded yet is still there", innerRecord)
			}
			assertOuterUntouched(t, e, outer, path, record)
		})
	}
}
