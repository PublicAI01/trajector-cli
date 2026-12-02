package lifecycle_test

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/follow/discover"
	"github.com/PublicAI01/trajector-cli/internal/harness/proxytest"
	"github.com/PublicAI01/trajector-cli/internal/lifecycle"
)

// sideBySide is two sessions that run at once, one started at the
// project root and one in a directory below it.
type sideBySide struct {
	t          *testing.T
	e          *env
	root       string
	sub        string
	subEnabled bool
	earlier    bool
	paths      map[string]string
	startDir   map[string]string
	written    map[string][]string
	indexes    map[string][]int
	sentIDs    map[string][]string
}

const (
	atRoot  = "0f1e2d3c-4444-4ddd-8ddd-000000000004"
	belowIt = "0f1e2d3c-5555-4eee-8eee-000000000005"
)

// beforeTheGrant is a time before every grant of the sandbox, so a walk
// counts a session file last written then as an earlier session.
var beforeTheGrant = time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)

// newSideBySide sets up the two sessions. subEnabled gives the
// directory below the root a grant of its own. earlier makes both
// session files ones a walk registers: each holds a line written
// before the grant, and every line written keeps the file's time
// before the grant.
func newSideBySide(t *testing.T, subEnabled, earlier bool) *sideBySide {
	t.Helper()
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	e.aProxylessTarget()
	e.enableProject()
	e.injectWithoutBaseURL()
	s := &sideBySide{
		t: t, e: e, root: e.canonicalRoot(), sub: e.below("sub"), subEnabled: subEnabled, earlier: earlier,
		paths: map[string]string{}, startDir: map[string]string{},
		written: map[string][]string{}, indexes: map[string][]int{}, sentIDs: map[string][]string{},
	}
	if subEnabled {
		e.grantRoot(s.sub, "tok-sub")
		proxytest.ProjectSettings(t, s.sub).Inject(e.deps.ExecPath, "")
	}
	for sid, dir := range map[string]string{atRoot: s.root, belowIt: s.sub} {
		s.startDir[sid] = dir
		s.paths[sid] = e.putSessionFile(discover.Encode(dir)+"/"+sid+".jsonl", "")
		if earlier {
			s.write(sid)
		}
	}
	return s
}

// owners is the project each session file belongs to: the root for
// every session, unless the directory below has a grant of its own and
// the session was started there.
func (s *sideBySide) owners() map[string]string {
	owners := map[string]string{}
	for sid, dir := range s.startDir {
		owners[sid] = s.root
		if s.subEnabled && dir == s.sub {
			owners[sid] = s.sub
		}
	}
	return owners
}

// another adds a session started in dir, with a line written.
func (s *sideBySide) another(dir string, n int) string {
	s.t.Helper()
	sid := fmt.Sprintf("0f1e2d3c-6666-4fff-8fff-%012d", n)
	s.startDir[sid] = dir
	s.paths[sid] = s.e.putSessionFile(discover.Encode(dir)+"/"+sid+".jsonl", "")
	s.write(sid)
	return sid
}

// write appends one line to sid's file.
func (s *sideBySide) write(sid string) {
	s.t.Helper()
	dir := s.startDir[sid]
	id := fmt.Sprintf("%s-%d", sid[:13], len(s.written[sid]))
	cwd, err := json.Marshal(dir)
	if err != nil {
		s.t.Fatal(err)
	}
	appendLine(s.t, s.paths[sid], `{"type":"assistant","cwd":`+string(cwd)+`,"sessionId":"`+sid+`","message":{"id":"`+id+`","role":"assistant"}}`)
	s.written[sid] = append(s.written[sid], id)
	if s.earlier {
		if err := os.Chtimes(s.paths[sid], beforeTheGrant, beforeTheGrant); err != nil {
			s.t.Fatal(err)
		}
	}
}

// hookInput is what the hook at the end of sid's turn is given.
func (s *sideBySide) hookInput(sid string) lifecycle.HookInput {
	dir := s.startDir[sid]
	return lifecycle.HookInput{SessionID: sid, SessionPath: s.paths[sid], Cwd: dir, HookEvent: "Stop"}
}

// turn writes one line of sid and runs the hook at the end of its turn.
func (s *sideBySide) turn(sid string) {
	s.t.Helper()
	s.write(sid)
	s.e.sessionStartedIn(s.startDir[sid])
	s.e.machine().SessionProgressed(s.t.Context(), s.startDir[sid], s.hookInput(sid))
}

// walk runs doctor in dir, which walks the tree of the project dir
// belongs to.
func (s *sideBySide) walk(dir string) {
	s.t.Helper()
	if _, err := s.e.machine().Doctor(s.t.Context(), dir, discardIO()); err != nil {
		s.t.Fatalf("doctor in %s: %v", dir, err)
	}
}

// walkBoth walks the root's project, and the one below it when it has
// a grant of its own.
func (s *sideBySide) walkBoth() {
	s.t.Helper()
	s.walk(s.root)
	if s.subEnabled {
		s.walk(s.sub)
	}
}

// read reads the session files of the project dir belongs to, and
// collects what that sent.
func (s *sideBySide) read(dir string) {
	s.t.Helper()
	s.e.machine().ReadSessionFiles(s.t.Context(), dir, discardIO())
	for _, rec := range s.e.takeRecords() {
		if rec.Kind != "segment" {
			continue
		}
		var head struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(rec.Raw, &head); err != nil {
			s.t.Fatal(err)
		}
		seg := parseSentSegment(s.t, rec.Raw)
		s.indexes[head.SessionID] = append(s.indexes[head.SessionID], seg.Index)
		s.sentIDs[head.SessionID] = append(s.sentIDs[head.SessionID], seg.IDs...)
	}
}

// readBoth reads for the root's project and for the one below it.
func (s *sideBySide) readBoth() {
	s.t.Helper()
	s.read(s.root)
	s.read(s.sub)
}

// entriesOf is the projects that hold an entry of sid's file.
func (s *sideBySide) entriesOf(sid string) []string {
	s.t.Helper()
	var in []string
	for _, project := range []string{s.root, s.sub} {
		if slices.Contains(s.e.registeredPaths(project), s.paths[sid]) {
			in = append(in, project)
		}
	}
	return in
}

// assertOneEntryEach fails unless each session file has one entry on
// the device, in the project it belongs to.
func (s *sideBySide) assertOneEntryEach(when string) {
	s.t.Helper()
	for sid, owner := range s.owners() {
		if in := s.entriesOf(sid); !slices.Equal(in, []string{owner}) {
			s.t.Errorf("%s: entries of %s in %q, want one in %s", when, sid, in, owner)
		}
	}
}

// assertSentInOrder fails unless each session sent indexes 0, 1, 2, …
// once each, and every line it wrote once.
func (s *sideBySide) assertSentInOrder(when string) {
	s.t.Helper()
	for sid := range s.paths {
		var want []int
		for i := range len(s.indexes[sid]) {
			want = append(want, i)
		}
		if !slices.Equal(s.indexes[sid], want) {
			s.t.Errorf("%s: %s sent indexes %v, want them from 0 in order, each once", when, sid, s.indexes[sid])
		}
		if !slices.Equal(s.sentIDs[sid], s.written[sid]) {
			s.t.Errorf("%s: %s sent lines %v, want %v, each once", when, sid, s.sentIDs[sid], s.written[sid])
		}
	}
}

// grants are the two cases of the directory below the root.
var grants = []struct {
	name       string
	subEnabled bool
}{
	{"the directory below has no grant of its own", false},
	{"the directory below has a grant of its own", true},
}

func TestSessionsAtTheRootAndBelowItKeepOneEntryAndTheirOwnIndexesAcrossAWalk(t *testing.T) {
	for _, g := range grants {
		t.Run(g.name, func(t *testing.T) {
			s := newSideBySide(t, g.subEnabled, false)

			s.turn(atRoot)
			s.turn(belowIt)
			s.read(s.root)
			s.turn(belowIt)
			s.read(s.sub)
			s.turn(atRoot)
			s.readBoth()
			s.assertOneEntryEach("before the walk")
			s.assertSentInOrder("before the walk")

			s.turn(belowIt)
			s.walk(s.root)
			s.assertOneEntryEach("right after the walk")

			s.turn(atRoot)
			s.read(s.sub)
			s.turn(belowIt)
			s.turn(atRoot)
			s.readBoth()
			s.assertOneEntryEach("after the walk")
			s.assertSentInOrder("after the walk")
		})
	}
}

func TestEarlierSessionsAtTheRootAndBelowItKeepOneEntryAndTheirOwnIndexesWhateverRegistersThemFirst(t *testing.T) {
	for _, g := range grants {
		for _, order := range []struct {
			name string
			run  func(s *sideBySide)
		}{
			{"walk first, hooks after the sessions resume", func(s *sideBySide) {
				s.walkBoth()
				s.assertOneEntryEach("after the walks")
				s.readBoth()
				s.turn(atRoot)
				s.turn(belowIt)
				s.assertOneEntryEach("after the hooks")
				s.readBoth()
				s.turn(belowIt)
				s.turn(atRoot)
			}},
			{"hooks first, walk after", func(s *sideBySide) {
				s.turn(belowIt)
				s.turn(atRoot)
				s.assertOneEntryEach("after the hooks")
				s.readBoth()
				s.walkBoth()
				s.assertOneEntryEach("after the walks")
				s.turn(atRoot)
				s.readBoth()
				s.turn(belowIt)
			}},
			{"outer walk, inner walk and hooks interleaved", func(s *sideBySide) {
				s.turn(belowIt)
				s.walk(s.root)
				s.assertOneEntryEach("after the outer walk")
				s.turn(atRoot)
				s.walk(s.sub)
				s.assertOneEntryEach("after the inner walk")
				s.read(s.sub)
				s.turn(belowIt)
				s.walk(s.root)
				s.turn(atRoot)
				s.read(s.root)
				s.walk(s.sub)
				s.turn(belowIt)
			}},
		} {
			t.Run(g.name+"/"+order.name, func(t *testing.T) {
				s := newSideBySide(t, g.subEnabled, true)

				order.run(s)
				s.readBoth()
				s.readBoth()

				s.assertOneEntryEach("at the end")
				s.assertSentInOrder("at the end")
				for sid := range s.paths {
					if len(s.written[sid]) < 3 {
						t.Errorf("%s wrote %v, want at least 3 lines", sid, s.written[sid])
					}
				}
			})
		}
	}
}

func TestAWalkAndHooksThatRegisterTheSameEarlierSessionFilesAtOnceLeaveOneEntryEach(t *testing.T) {
	const rounds, perDir = 3, 12
	for _, g := range grants {
		t.Run(g.name, func(t *testing.T) {
			for round := range rounds {
				s := newSideBySide(t, g.subEnabled, true)
				var sids []string
				for n := range perDir {
					sids = append(sids, s.another(s.root, 2*n), s.another(s.sub, 2*n+1))
				}
				// Each hook runs in a directory below the one its session
				// was started in, so the entry it makes carries a subpath
				// and the one a walk makes does not.
				delete(s.e.environ, lifecycle.ProjectDirEnv)
				deeper := map[string]string{s.root: s.e.below("deeper"), s.sub: s.e.below("sub/deeper")}
				m := s.e.machine()
				ctx := t.Context()
				start := make(chan struct{})
				var wg sync.WaitGroup
				for _, dir := range []string{s.root, s.sub} {
					wg.Go(func() {
						<-start
						_, _ = m.Doctor(ctx, dir, discardIO())
					})
				}
				backward := slices.Clone(sids)
				slices.Reverse(backward)
				for _, order := range [][]string{sids, backward} {
					wg.Go(func() {
						<-start
						for _, sid := range order {
							in := s.hookInput(sid)
							in.Cwd = deeper[s.startDir[sid]]
							m.SessionProgressed(ctx, in.Cwd, in)
						}
					})
				}
				close(start)
				wg.Wait()

				byWalk := 0
				for _, project := range []string{s.root, s.sub} {
					for _, f := range s.e.registeredFiles(project) {
						if f.Subpath == "" {
							byWalk++
						}
					}
				}
				t.Logf("round %d: %d of %d session files registered by a walk, the rest by a hook", round, byWalk, len(s.paths))
				for sid, owner := range s.owners() {
					if in := s.entriesOf(sid); !slices.Equal(in, []string{owner}) {
						s.walk(s.root)
						t.Fatalf("round %d: entries of %s in %q, want one in %s; after one more doctor: %q", round, sid, in, owner, s.entriesOf(sid))
					}
				}
				s.readBoth()
				s.readBoth()
				s.assertSentInOrder(fmt.Sprintf("round %d", round))
			}
		})
	}
}
