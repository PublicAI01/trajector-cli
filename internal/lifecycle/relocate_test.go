package lifecycle_test

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/follow/discover"
	"github.com/PublicAI01/trajector-cli/internal/harness/fakeplatform"
	"github.com/PublicAI01/trajector-cli/internal/harness/proxytest"
	"github.com/PublicAI01/trajector-cli/internal/lifecycle"
	"github.com/PublicAI01/trajector-cli/internal/spool"
)

const relocatedSession = "5a9e1c0d-7b2f-4e61-9d3a-0c8b4f2e6a71"

type sentSegment struct {
	RecordID string
	File     string
	Index    int
	IDs      []string
}

type relocation struct {
	t        *testing.T
	e        *env
	root     string
	worktree string
	home     string
	away     string
	written  []string
	sent     []sentSegment
	timeline strings.Builder
}

func newRelocation(t *testing.T) *relocation {
	t.Helper()
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	e.aProxylessTarget()
	e.enableProject()
	e.injectWithoutBaseURL()
	root := e.canonicalRoot()
	worktree := filepath.Join(root, ".claude", "worktrees", "wt1")
	if err := os.MkdirAll(worktree, 0o700); err != nil {
		t.Fatal(err)
	}
	r := &relocation{
		t:        t,
		e:        e,
		root:     root,
		worktree: worktree,
		home:     filepath.Join(e.sessionFilesRoot(), discover.Encode(root)),
		away:     filepath.Join(e.sessionFilesRoot(), discover.Encode(worktree)),
	}
	e.putSessionFile(discover.Encode(root)+"/"+relocatedSession+".jsonl", "")
	e.putSessionFile(discover.Encode(root)+"/"+relocatedSession+"/subagents/agent-a1.jsonl", "")
	return r
}

func (*relocation) mainIn(dir string) string {
	return filepath.Join(dir, relocatedSession+".jsonl")
}

func (*relocation) agentIn(dir string) string {
	return filepath.Join(dir, relocatedSession, "subagents", "agent-a1.jsonl")
}

func (r *relocation) turn(dir, cwd string) {
	r.t.Helper()
	n := len(r.written) / 2
	mainID, agentID := fmt.Sprintf("m-%d", n), fmt.Sprintf("a-%d", n)
	cwdJSON, err := json.Marshal(cwd)
	if err != nil {
		r.t.Fatal(err)
	}
	appendLine(r.t, r.mainIn(dir), `{"type":"assistant","cwd":`+string(cwdJSON)+`,"sessionId":"`+relocatedSession+`","message":{"id":"`+mainID+`","role":"assistant"}}`)
	appendLine(r.t, r.agentIn(dir), `{"type":"assistant","agentId":"a1","cwd":`+string(cwdJSON)+`,"sessionId":"`+relocatedSession+`","message":{"id":"`+agentID+`","role":"assistant"}}`)
	r.written = append(r.written, mainID, agentID)
	r.e.machine().SessionProgressed(r.t.Context(), cwd, lifecycle.HookInput{
		SessionID:   relocatedSession,
		SessionPath: r.mainIn(dir),
		Cwd:         cwd,
		HookEvent:   "Stop",
	})
	r.note(fmt.Sprintf("hook cwd=%s path=%s", r.label(cwd), r.label(r.mainIn(dir))))
}

func (r *relocation) move(from, to, cwd string) {
	r.t.Helper()
	if err := os.MkdirAll(to, 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Rename(r.mainIn(from), r.mainIn(to)); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(from, relocatedSession), filepath.Join(to, relocatedSession)); err != nil {
		r.t.Fatal(err)
	}
	cwdJSON, err := json.Marshal(cwd)
	if err != nil {
		r.t.Fatal(err)
	}
	appendLine(r.t, r.mainIn(to), `{"type":"relocated","relocatedCwd":`+string(cwdJSON)+`}`)
	r.note("moved to " + r.label(to))
}

func (r *relocation) read() {
	r.t.Helper()
	r.readIn(r.e.project)
}

func (r *relocation) readIn(project string) {
	r.t.Helper()
	r.e.machine().ReadSessionFiles(r.t.Context(), project, discardIO())
	r.collect()
}

func (r *relocation) collect() {
	r.t.Helper()
	var indexes []string
	for _, rec := range r.e.sandbox.Records() {
		if rec.Kind != "segment" {
			continue
		}
		seg := parseSentSegment(r.t, rec.Raw)
		r.sent = append(r.sent, seg)
		indexes = append(indexes, fmt.Sprintf("%s#%d%v", cmpOrMain(seg.File), seg.Index, seg.IDs))
	}
	sp, err := spool.Open(r.e.layout().SpoolDir(), 0)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := sp.DeleteRecordsWhere(func(spool.Record) bool { return true }); err != nil {
		r.t.Fatal(err)
	}
	slices.Sort(indexes)
	r.note(fmt.Sprintf("read sent %v held %d", indexes, len(r.e.sandbox.HeldRecords())))
}

func cmpOrMain(file string) string {
	if file == "" {
		return "main"
	}
	return filepath.Base(file)
}

func parseSentSegment(t *testing.T, raw []byte) sentSegment {
	t.Helper()
	var rec struct {
		RecordID     string `json:"record_id"`
		File         string `json:"file"`
		SegmentIndex int    `json:"segment_index"`
		Lines        string `json:"lines"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	seg := sentSegment{RecordID: rec.RecordID, File: rec.File, Index: rec.SegmentIndex}
	for line := range strings.SplitSeq(strings.TrimSpace(rec.Lines), "\n") {
		var l struct {
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &l) == nil && l.Message.ID != "" {
			seg.IDs = append(seg.IDs, l.Message.ID)
		}
	}
	return seg
}

func (r *relocation) note(event string) {
	fmt.Fprintf(&r.timeline, "%s\n  root registry: %s\n  worktree registry: %s\n", event,
		r.entries(r.root), r.entries(r.worktree))
}

func (r *relocation) entries(project string) string {
	var out []string
	for _, f := range r.e.registeredFiles(project) {
		out = append(out, fmt.Sprintf("{%s inode=%d offset=%d next=%d subpath=%q}",
			r.label(f.Path), f.Inode, f.Offset, f.NextSegment, f.Subpath))
	}
	return "[" + strings.Join(out, " ") + "]"
}

func (r *relocation) label(path string) string {
	for _, place := range [][2]string{{r.away, "<worktree projects>"}, {r.home, "<root projects>"}, {r.worktree, "<worktree>"}, {r.root, "<root>"}} {
		if rest, ok := strings.CutPrefix(path, place[0]); ok && (rest == "" || rest[0] == filepath.Separator) {
			return place[1] + filepath.ToSlash(rest)
		}
	}
	return path
}

func (r *relocation) assertEveryLineKeptUnderAnIndexNotSentBefore() {
	r.t.Helper()
	kept := map[string]sentSegment{}
	var reused []string
	for _, seg := range r.sent {
		first, ok := kept[seg.RecordID]
		if !ok {
			kept[seg.RecordID] = seg
			continue
		}
		reused = append(reused, fmt.Sprintf("%s#%d first %v, again %v", cmpOrMain(seg.File), seg.Index, first.IDs, seg.IDs))
	}
	keptIDs := map[string]bool{}
	for _, seg := range kept {
		for _, id := range seg.IDs {
			keptIDs[id] = true
		}
	}
	var lost []string
	for _, id := range r.written {
		if !keptIDs[id] {
			lost = append(lost, id)
		}
	}
	if len(reused) > 0 || len(lost) > 0 {
		r.t.Errorf("segment indexes sent twice: %v\nlines in no first-sent segment: %v\ntimeline:\n%s", reused, lost, r.timeline.String())
	}
}

func (r *relocation) readThreeTurnsAtTheRoot() {
	r.t.Helper()
	for range 3 {
		r.turn(r.home, r.root)
		r.read()
	}
}

func (r *relocation) everyLineSent() bool {
	sent := map[string]bool{}
	for _, seg := range r.sent {
		for _, id := range seg.IDs {
			sent[id] = true
		}
	}
	for _, id := range r.written {
		if !sent[id] {
			return false
		}
	}
	return true
}

func TestAProjectEnabledAgainAsksForWhatItsSessionsWroteWhileItWasDisabled(t *testing.T) {
	r := newRelocation(t)
	r.readThreeTurnsAtTheRoot()
	if err := r.e.machine().Disable(t.Context(), r.e.project, false, r.e.io()); err != nil {
		t.Fatal(err)
	}
	r.turn(r.home, r.root)

	servedProxy(t, r.e)
	if err := r.e.machine().Enable(t.Context(), r.e.project, lifecycle.EnableChoices{Shape: proxytest.WithoutProxy}, r.e.io()); err != nil {
		t.Fatalf("enable: %v\nstdout: %s", err, r.e.stdout)
	}

	r.awaitEveryLineSent()
	r.assertEveryLineKeptUnderAnIndexNotSentBefore()
}

func TestASessionMovedIntoAWorktreeAndBackAfterAReadKeepsEveryLineUnderANewSegmentIndex(t *testing.T) {
	r := newRelocation(t)
	r.readThreeTurnsAtTheRoot()

	r.move(r.home, r.away, r.worktree)
	r.turn(r.away, r.worktree)
	r.read()
	r.move(r.away, r.home, r.root)
	r.turn(r.home, r.root)
	r.read()
	r.turn(r.home, r.root)
	r.read()

	r.assertEveryLineKeptUnderAnIndexNotSentBefore()
}

func TestASessionMovedIntoAWorktreeForGoodKeepsEveryLineUnderANewSegmentIndex(t *testing.T) {
	r := newRelocation(t)
	r.readThreeTurnsAtTheRoot()

	r.move(r.home, r.away, r.worktree)
	for range 3 {
		r.turn(r.away, r.worktree)
		r.read()
	}

	r.assertEveryLineKeptUnderAnIndexNotSentBefore()
}

func TestASessionMovedIntoAWorktreeAndBackUnreadKeepsEveryLineUnderANewSegmentIndex(t *testing.T) {
	r := newRelocation(t)
	r.readThreeTurnsAtTheRoot()

	r.move(r.home, r.away, r.worktree)
	r.turn(r.away, r.worktree)
	r.move(r.away, r.home, r.root)
	r.turn(r.home, r.root)
	r.read()
	r.turn(r.home, r.root)
	r.read()

	r.assertEveryLineKeptUnderAnIndexNotSentBefore()
}

func (r *relocation) anotherEnabledProject() (root, sessions string) {
	r.t.Helper()
	root = proxytest.CanonicalRoot(r.t, r.t.TempDir())
	r.e.sandbox.GrantProject(proxytest.Grant{
		Token:         "tok-other",
		ProjectIDHash: proxytest.ProjectIDHash(root),
		RootPath:      root,
		Upstream:      "https://api.anthropic.com",
	})
	proxytest.ProjectSettings(r.t, root).Inject(r.e.deps.ExecPath, "")
	return root, filepath.Join(r.e.sessionFilesRoot(), discover.Encode(root))
}

func TestASessionMovedToAnotherEnabledProjectAndBackBeforeAReadKeepsEveryLineUnderANewSegmentIndex(t *testing.T) {
	r := newRelocation(t)
	r.readThreeTurnsAtTheRoot()
	other, otherSessions := r.anotherEnabledProject()

	r.move(r.home, otherSessions, other)
	r.hook(otherSessions, other)
	r.turn(otherSessions, other)
	r.readIn(other)
	r.turn(otherSessions, other)
	r.readIn(other)
	r.move(otherSessions, r.home, r.root)
	r.hook(r.home, r.root)
	r.turn(r.home, r.root)
	r.read()

	r.assertEveryLineKeptUnderAnIndexNotSentBefore()
}

// hook names the session from dir, as a hook that reports no new line
// does when the session starts a turn.
func (r *relocation) hook(dir, cwd string) {
	r.t.Helper()
	r.e.machine().SessionProgressed(r.t.Context(), cwd, lifecycle.HookInput{
		SessionID:   relocatedSession,
		SessionPath: r.mainIn(dir),
		Cwd:         cwd,
		HookEvent:   "UserPromptSubmit",
	})
	r.note(fmt.Sprintf("hook cwd=%s path=%s, no new line", r.label(cwd), r.label(r.mainIn(dir))))
}

func TestASessionMovedFromADisabledProjectIntoAnEnabledOneSendsNoLineWrittenBeforeTheMove(t *testing.T) {
	r := newRelocation(t)
	r.readThreeTurnsAtTheRoot()
	other, otherSessions := r.anotherEnabledProject()
	r.disable(false)
	r.turn(r.home, r.root)
	withdrawn := slices.Clone(r.written[len(r.written)-2:])

	r.move(r.home, otherSessions, other)
	r.hook(otherSessions, other)
	r.turn(otherSessions, other)
	r.readIn(other)
	r.written = slices.DeleteFunc(r.written, func(id string) bool { return slices.Contains(withdrawn, id) })

	for _, seg := range r.sent {
		for _, id := range withdrawn {
			if slices.Contains(seg.IDs, id) {
				t.Errorf("%s#%d holds %s, written in the disabled project\ntimeline:\n%s", cmpOrMain(seg.File), seg.Index, id, r.timeline.String())
			}
		}
	}
	r.assertEveryLineKeptUnderAnIndexNotSentBefore()
}

func (r *relocation) disable(purge bool) {
	r.t.Helper()
	r.e.service.Stub("POST", "/v1/data-deletions", fakeplatform.JSON(202, map[string]any{}))
	if err := r.e.machine().Disable(r.t.Context(), r.e.project, purge, r.e.io()); err != nil {
		r.t.Fatalf("disable: %v\nstdout: %s\nstderr: %s", err, r.e.stdout, r.e.stderr)
	}
	r.note(fmt.Sprintf("disable purge=%v", purge))
}

func (r *relocation) enable(skipEarlier bool) {
	r.t.Helper()
	choices := lifecycle.EnableChoices{Shape: proxytest.WithoutProxy, SkipEarlier: skipEarlier}
	r.e.startProxy()
	if err := r.e.machine().Enable(r.t.Context(), r.e.project, choices, r.e.io()); err != nil {
		r.t.Fatalf("enable: %v\nstdout: %s\nstderr: %s", err, r.e.stdout, r.e.stderr)
	}
	r.e.aProxylessTarget()
	r.note(fmt.Sprintf("enable skip-earlier=%v", skipEarlier))
}

func TestAProjectDisabledAndEnabledAgainSendsEveryLineOnceUnderANewSegmentIndex(t *testing.T) {
	for _, tc := range []struct {
		name               string
		purge, skipEarlier bool
	}{
		{"earlier sessions read", false, false},
		{"earlier sessions skipped", false, true},
		{"purged", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRelocation(t)
			r.readThreeTurnsAtTheRoot()

			r.disable(tc.purge)
			if paths := r.e.registeredPaths(r.root); len(paths) != 0 {
				t.Fatalf("registered after disable: %q, want none", paths)
			}
			r.turn(r.home, r.root)
			r.enable(tc.skipEarlier)
			r.turn(r.home, r.root)
			r.read()

			r.assertEveryLineKeptUnderAnIndexNotSentBefore()
		})
	}
}

func TestASessionStartedAtTheRootThatMovesIntoAnotherEnabledProjectIsSentByThatProject(t *testing.T) {
	r := newRelocation(t)
	r.e.sessionStartedIn(r.root)
	r.readThreeTurnsAtTheRoot()
	other, otherSessions := r.anotherEnabledProject()

	r.move(r.home, otherSessions, other)
	r.hook(otherSessions, other)
	for range 3 {
		r.turn(otherSessions, other)
		r.readIn(other)
	}

	if got := r.e.registeredPaths(other); !slices.Equal(got, []string{r.mainIn(otherSessions), r.agentIn(otherSessions)}) {
		t.Errorf("registry of the project moved into = %q, want both files of the session", got)
	}
	if got := r.e.registeredPaths(r.root); len(got) != 0 {
		t.Errorf("registry of the project left = %q, want nothing", got)
	}
	r.assertEveryLineKeptUnderAnIndexNotSentBefore()
}

// end runs the hook a session runs when it ends, from cwd.
func (r *relocation) end(dir, cwd string) {
	r.t.Helper()
	r.e.machine().SessionEnded(r.t.Context(), cwd, lifecycle.HookInput{
		SessionID:   relocatedSession,
		SessionPath: r.mainIn(dir),
		Cwd:         cwd,
		HookEvent:   "SessionEnd",
	})
	r.note(fmt.Sprintf("session end cwd=%s", r.label(cwd)))
}

// awaitEveryLineSent collects what a resident process reads until every
// line written is sent, or for 10 seconds.
func (r *relocation) awaitEveryLineSent() {
	r.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !r.everyLineSent() && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		r.collect()
	}
}

func TestASessionThatGoesIntoAnotherEnabledRootWithoutItsFileIsSentByTheProjectItStartedIn(t *testing.T) {
	r := newRelocation(t)
	r.e.sessionStartedIn(r.root)
	r.readThreeTurnsAtTheRoot()
	r.end(r.home, r.root)
	other, _ := r.anotherEnabledProject()
	servedProxy(t, r.e)

	for range 3 {
		r.turn(r.home, other)
	}
	r.awaitEveryLineSent()

	if got := r.e.registeredPaths(other); len(got) != 0 {
		t.Errorf("registry of the root the session went into = %q, want nothing", got)
	}
	r.assertEveryLineKeptUnderAnIndexNotSentBefore()
}

func TestAnOuterProjectsColdEntryIsReadWhenItsSessionResumesInAnInnerProjectEnabledLater(t *testing.T) {
	r := newRelocation(t)
	r.readThreeTurnsAtTheRoot()
	r.end(r.home, r.root)
	inner := r.e.below("inner")
	r.e.grantRoot(inner, "tok-inner")
	r.e.sessionStartedIn(inner)
	servedProxy(t, r.e)

	for range 3 {
		r.turn(r.home, inner)
	}
	r.awaitEveryLineSent()

	if got := r.e.registeredPaths(inner); len(got) != 0 {
		t.Errorf("inner registry = %q, want nothing while the outer entry stands", got)
	}
	r.assertEveryLineKeptUnderAnIndexNotSentBefore()
}
