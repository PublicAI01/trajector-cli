package follow_test

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/follow"
)

func TestTakeOver_ANewPathOfTheSameProjectGoesOnFromTheEntryWhoseFileMovedAway(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	before := readOneLine(t, a, path)
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	moveFile(t, path, moved)
	second := assistantLine("m2", 0, "two")
	appendFile(t, moved, second)

	a.register(moved, "sub")
	n := len(a.handed)
	a.reader.Advance(moved)

	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{second}) {
		t.Errorf("handed at the new path: indexes %v lines %q, want only the new line under index %d", indexes, lines, before.NextSegment)
	}
	if paths, err := registeredPaths(a.registry); err != nil || !slices.Equal(paths, []string{moved}) {
		t.Errorf("Contents().Paths = %q, %v, want only the new path", paths, err)
	}
	if f := a.entry(moved); f.Subpath != "sub" {
		t.Errorf("entry = %+v, want the subpath of the registration", f)
	}
	if _, err := os.Stat(keptFileOf(a.dir, sessionID, "")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("kept cursor: stat = %v, want none once the cursor was taken over", err)
	}
}

func TestTakeOver_AnEntryAnotherPlacedFirstLeavesTheMovedEntryAndItsCursorAsTheyAre(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	before := readOneLine(t, a, path)
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	moveFile(t, path, moved)
	follow.BeforeTakingUp(t, func(target string) {
		if err := follow.PlaceNew(target, fmt.Appendf(nil, `{"path":%q,"inode":0,"size":0,"offset":0,"next_segment":0,"message_ids":[]}`, moved)); err != nil {
			t.Fatal(err)
		}
	})

	a.register(moved, "")

	if f := a.entry(path); !sameFile(f, before) {
		t.Errorf("moved entry = %+v, want it as it was: %+v", f, before)
	}
}

func TestKeptCursor_StaysWhenAnotherPlacesTheEntryFirst(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	readOneLine(t, a, path)
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	moveFile(t, path, moved)
	a.reader.Advance(path)
	moveFile(t, moved, path)
	follow.BeforeTakingUp(t, func(target string) {
		if err := follow.PlaceNew(target, fmt.Appendf(nil, `{"path":%q,"inode":0,"size":0,"offset":0,"next_segment":0,"message_ids":[]}`, path)); err != nil {
			t.Fatal(err)
		}
	})

	a.register(path, "")

	if _, err := os.Stat(keptFileOf(a.dir, sessionID, "")); err != nil {
		t.Errorf("kept cursor once another placed the entry first: stat = %v, want it kept", err)
	}
}

func TestTakeOver_AFileMovedIntoAnotherProjectAndBackSendsNoLineAgain(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	writeFile(t, path, userLine(1)+assistantLine("m1", 0, "one"))
	a.register(path, "")
	a.answer = follow.Stored
	a.reader.Advance(path)
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	moveFile(t, path, moved)

	mustRegister(t, a.registry, otherProject, moved)
	second := writtenIn(otherRoot, userLine(2)+assistantLine("m2", 0, "two"))
	appendFile(t, moved, second)
	a.otherReader().Advance(moved)
	moveFile(t, moved, path)
	a.register(path, "")
	third := userLine(3) + assistantLine("m3", 0, "three")
	appendFile(t, path, third)
	a.reader.Advance(path)

	want := slices.Concat(strings.SplitAfter(second, "\n")[:2], strings.SplitAfter(third, "\n")[:2])
	if indexes, lines := a.handedSince(1); !slices.Equal(indexes, []int{1, 2}) || !slices.Equal(lines, want) {
		t.Errorf("handed after the moves: indexes %v lines %q, want each new line once under the next index", indexes, lines)
	}
	if files, err := a.registry.Files(otherProject); err != nil || len(files) != 0 {
		t.Errorf("Files(other project) = %+v, %v, want its entry gone with the file", files, err)
	}
}

func TestTakeOver_AnotherProjectSendsWhatFollowsAMoveIntoItThatTheProjectLeftHadReadAsAMoveOut(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	before := readOneLine(t, a, path)
	appendFile(t, path, relocatedLine(otherRoot))
	a.reader.Advance(path)
	if f := a.entry(path); !f.Outside {
		t.Fatalf("entry after the move out = %+v, want it outside", f)
	}
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	moveFile(t, path, moved)

	mustRegister(t, a.registry, otherProject, moved)
	second := writtenIn(otherRoot, assistantLine("m2", 0, "two"))
	appendFile(t, moved, second)
	n := len(a.handed)
	a.otherReader().Advance(moved)

	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{second}) {
		t.Errorf("handed in the other project: indexes %v lines %q, want only the line written there under index %d", indexes, lines, before.NextSegment)
	}
}

func TestTakeOver_AnotherProjectSendsNoEarlierLineOfASessionThatCameThroughAThirdPlace(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	before := readOneLine(t, a, path)
	third := filepath.Join(filepath.Dir(otherRoot), "elsewhere")
	appendFile(t, path, assistantLine("m2", 0, "unread")+relocatedLine(third)+
		writtenIn(third, assistantLine("m3", 0, "elsewhere"))+relocatedLine(otherRoot))
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	moveFile(t, path, moved)

	mustRegister(t, a.registry, otherProject, moved)
	fourth := writtenIn(otherRoot, assistantLine("m4", 0, "four"))
	appendFile(t, moved, fourth)
	n := len(a.handed)
	a.otherReader().Advance(moved)

	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{fourth}) {
		t.Errorf("handed in the other project: indexes %v lines %q, want only the line written after it took the file over, under index %d", indexes, lines, before.NextSegment)
	}
}

func TestTakeOver_AnotherProjectReadsAnAgentLineWrittenAfterItTookTheSessionOverBeforeItReadsTheMainFile(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	agent := agentPath(path, "subagents")
	readOneLine(t, a, path)
	writeFile(t, agent, userLine(1))
	a.register(agent, "")
	a.reader.Advance(agent)
	appendFile(t, path, relocatedLine(filepath.Join(filepath.Dir(otherRoot), "elsewhere"))+relocatedLine(otherRoot))
	dir := t.TempDir()
	moved, movedAgent := filepath.Join(dir, sessionID+".jsonl"), agentPath(filepath.Join(dir, sessionID+".jsonl"), "subagents")
	moveFile(t, path, moved)
	moveFile(t, strings.TrimSuffix(path, ".jsonl"), strings.TrimSuffix(moved, ".jsonl"))

	mustRegister(t, a.registry, otherProject, moved, movedAgent)
	appendFile(t, moved, writtenIn(otherRoot, assistantLine("m2", 0, "two")))
	second := writtenIn(otherRoot, assistantLine("a2", 0, "two"))
	appendFile(t, movedAgent, second)
	n := len(a.handed)
	a.otherReader().Advance(movedAgent)

	if _, lines := a.handedSince(n); !slices.Equal(lines, []string{second}) {
		t.Errorf("handed for the agent file: lines %q, want the line written after the other project took it over", lines)
	}
}

func TestTakeOver_ANewPathWhoseMovedEntryIsHeldIsRegisteredOnlyOnceItCanBeTakenOver(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	before := readOneLine(t, a, path)
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	moveFile(t, path, moved)
	second := assistantLine("m2", 0, "two")
	appendFile(t, moved, second)
	release := follow.HoldEntry(t, a.registry, project, path)
	follow.SetEntryLockWait(t, 20*time.Millisecond)

	a.register(moved, "")

	if paths, err := registeredPaths(a.registry); err != nil || !slices.Equal(paths, []string{path}) {
		t.Errorf("Contents().Paths while the moved entry is held = %q, %v, want no entry made for the new path", paths, err)
	}
	release()
	a.register(moved, "")
	n := len(a.handed)
	a.reader.Advance(moved)

	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{second}) {
		t.Errorf("handed once the entry was let go: indexes %v lines %q, want only the new line under index %d", indexes, lines, before.NextSegment)
	}
}

func TestTakeOver_AFileBackAtItsPathBeforeItsEntryWasLockedKeepsOneEntry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		back    func(moved, path string) error
		follows bool
	}{
		{"as a symbolic link", os.Symlink, true},
		{"as a hard link", os.Link, true},
		{"moved back", os.Rename, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireSessionSources(t)
			a := newAdvancing(t)
			path := mainPath(t)
			before := readOneLine(t, a, path)
			moved := mainPath(t)
			moveFile(t, path, moved)
			follow.BeforeTakingUp(t, func(string) {
				if err := tc.back(moved, path); err != nil {
					t.Fatal(err)
				}
			})

			a.register(moved, "sub")

			stands := path
			if tc.follows {
				stands = moved
			}
			if paths, err := registeredPaths(a.registry); err != nil || !slices.Equal(paths, []string{stands}) {
				t.Errorf("Contents().Paths = %q, %v, want only %q", paths, err, stands)
			}
			second := assistantLine("m2", 0, "two")
			appendFile(t, stands, second)
			n := len(a.handed)
			a.reader.Advance(path)
			a.reader.Advance(moved)
			if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{second}) {
				t.Errorf("handed after the file came back: indexes %v lines %q, want only the new line under index %d", indexes, lines, before.NextSegment)
			}
		})
	}
}

func TestRegisterAll_ASessionWhoseMainFileIsAlsoAtItsOldPathIsReadAsOneSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		back func(t *testing.T, link func())
	}{
		{"before the registration", func(_ *testing.T, link func()) { link() }},
		{"during the registration", func(t *testing.T, link func()) {
			t.Helper()
			follow.BeforeTakingUp(t, func(string) { link() })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireSessionSources(t)
			a := newAdvancing(t)
			a.answer = follow.Stored
			path, moved := mainPath(t), mainPath(t)
			readOneLine(t, a, path)
			moveFile(t, path, moved)
			tc.back(t, func() { _ = os.Symlink(moved, path) })
			agent := agentPath(moved, "subagents")
			writeFile(t, agent, assistantLine("a1", 0, "agent"))

			if err := a.registry.RegisterAll(project, []string{moved, agent}, ""); err != nil {
				t.Fatal(err)
			}

			wantReadAsOneSession(t, a, moved, moved, agent)
		})
	}
}

// wantReadAsOneSession fails unless the entry that stands for main is
// of the session both files belong to, and what the agent file is given
// while the session is outside is handed to no one.
func wantReadAsOneSession(t *testing.T, a *advancing, main string, files ...string) {
	t.Helper()
	_, held, ok := a.registry.Holder(project, main)
	read, err := a.registry.SessionFiles(project, held)
	var paths []string
	for _, f := range read {
		paths = append(paths, f.Path)
	}
	slices.Sort(files)
	slices.Sort(paths)
	if !ok || err != nil || !slices.Equal(paths, files) {
		t.Errorf("files read with %s = %q, %v, want %q", main, paths, err, files)
	}
	appendFile(t, main, relocatedLine("/elsewhere"))
	for _, path := range files {
		if strings.Contains(path, "agent-") {
			appendFile(t, path, writtenIn("/elsewhere", assistantLine("a2", 0, "outside")))
		}
	}
	n := len(a.handed)
	for _, f := range read {
		a.reader.Advance(f.Path)
	}
	if _, lines := a.handedSince(n); strings.Contains(strings.Join(lines, ""), "outside") {
		t.Errorf("handed %q, want nothing the agent wrote while its session was outside", lines)
	}
}

func TestRegisterAll_AFileWhoseEntryIsAtALinkToNothingIsReadAtItsPath(t *testing.T) {
	requireSessionSources(t)
	a := newAdvancing(t)
	path, moved, last := mainPath(t), mainPath(t), mainPath(t)
	before := readOneLine(t, a, path)
	moveFile(t, path, last)
	if err := os.Symlink(moved, path); err != nil {
		t.Fatal(err)
	}

	a.register(last, "")

	second := assistantLine("m2", 0, "two")
	appendFile(t, last, second)
	n := len(a.handed)
	a.reader.Advance(last)
	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{second}) {
		t.Errorf("handed: indexes %v lines %q, want only the new line under index %d", indexes, lines, before.NextSegment)
	}
}

func TestRegisterAll_ASearchThatFindsOneFileAtTwoPathsMakesOneEntryAndMovesNone(t *testing.T) {
	requireSessionSources(t)
	a := newAdvancing(t)
	path, linked := mainPath(t), mainPath(t)
	writeFile(t, path, "")
	if err := os.Link(path, linked); err != nil {
		t.Fatal(err)
	}
	for _, found := range [][]string{{path, linked}, {linked, path}} {
		if err := a.registry.RegisterAll(project, found, ""); err != nil {
			t.Fatal(err)
		}
		if paths, err := registeredPaths(a.registry); err != nil || !slices.Equal(paths, []string{path}) {
			t.Errorf("Contents().Paths after finding %q = %q, %v, want only %q", found, paths, err, path)
		}
	}
}

func TestRegisterAll_ALinkToAFileWhoseEntryNeedsALaterBuildGetsNoEntry(t *testing.T) {
	requireSessionSources(t)
	a := newAdvancing(t)
	path, linked := mainPath(t), mainPath(t)
	readOneLine(t, a, path)
	setKey(t, entryFileOf(a.dir, path), "needs", `["later"]`)
	if err := os.Symlink(path, linked); err != nil {
		t.Fatal(err)
	}

	a.register(linked, "")

	if paths, err := registeredPaths(a.registry); err != nil || !slices.Equal(paths, []string{path}) {
		t.Errorf("Contents().Paths = %q, %v, want only %q", paths, err, path)
	}
}

func TestRegisterAll_AnEntryThatMovesDuringTheListingIsFollowed(t *testing.T) {
	requireSessionSources(t)
	for name, listsOldPath := range map[string]bool{
		"the listing holds the path it left": true,
		"the listing holds neither path":     false,
	} {
		t.Run(name, func(t *testing.T) {
			a := newAdvancing(t)
			paths := []string{mainPath(t), mainPath(t), mainPath(t)}
			readOneLine(t, a, paths[0])
			for _, linked := range paths[1:] {
				if err := os.Link(paths[0], linked); err != nil {
					t.Fatal(err)
				}
			}
			moved := false
			follow.ListingEntryFiles(t, func(dir string, read func(string) ([]os.DirEntry, error)) ([]os.DirEntry, error) {
				names, err := read(dir)
				if moved {
					return names, err
				}
				moved = true
				a.register(paths[1], "")
				if !listsOldPath {
					names = slices.DeleteFunc(names, func(e os.DirEntry) bool { return e.Name() == digestOf(paths[0])+".json" })
				}
				return names, err
			})

			a.register(paths[2], "")

			if stand, err := registeredPaths(a.registry); err != nil || !slices.Equal(stand, paths[2:]) {
				t.Errorf("Contents().Paths = %q, %v, want only %q", stand, err, paths[2])
			}
		})
	}
}

func TestRegisterAll_RegistrationsOfOneFileAtThreePathsAtOnceLeaveOneEntry(t *testing.T) {
	requireSessionSources(t)
	for range 5 {
		a := newAdvancing(t)
		paths := []string{mainPath(t), mainPath(t), mainPath(t)}
		readOneLine(t, a, paths[0])
		for _, linked := range paths[1:] {
			if err := os.Link(paths[0], linked); err != nil {
				t.Fatal(err)
			}
		}

		var wg sync.WaitGroup
		for g := range 6 {
			wg.Go(func() {
				r := follow.Open(a.dir)
				for i := range 6 {
					if err := r.RegisterAll(project, []string{paths[(g+i)%len(paths)]}, ""); err != nil {
						t.Error(err)
					}
				}
			})
		}
		wg.Wait()

		if stand, err := registeredPaths(a.registry); err != nil || len(stand) != 1 {
			t.Fatalf("Contents().Paths = %q, %v, want one", stand, err)
		}
	}
}

func TestHolder_NamesTheOldPathWhileItsEntryIsHeldFromFollowingTheFile(t *testing.T) {
	requireSessionSources(t)
	follow.SetEntryLockWait(t, 20*time.Millisecond)
	a := newAdvancing(t)
	path, linked := mainPath(t), mainPath(t)
	readOneLine(t, a, path)
	if err := os.Symlink(path, linked); err != nil {
		t.Fatal(err)
	}
	release := follow.HoldEntry(t, a.registry, project, path)
	defer release()

	a.register(linked, "")

	if _, held, ok := a.registry.Holder(project, linked); !ok || held != path {
		t.Errorf("Holder = %q, %v, want the entry at %q", held, ok, path)
	}
}

func TestRegisterAll_MakesNoEntryForAPathItsFileLeftWhileAnEntryOfTheSessionFileStands(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	before := readOneLine(t, a, path)
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	away := filepath.Join(t.TempDir(), "away.jsonl")
	moveFile(t, path, away)

	a.register(moved, "")

	if paths, err := registeredPaths(a.registry); err != nil || !slices.Equal(paths, []string{path}) {
		t.Errorf("Contents().Paths while no file is at the new path = %q, %v, want no entry made for it", paths, err)
	}
	moveFile(t, away, moved)
	second := assistantLine("m2", 0, "two")
	appendFile(t, moved, second)
	a.register(moved, "")
	n := len(a.handed)
	a.reader.Advance(moved)
	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{second}) {
		t.Errorf("handed once the file is at the new path: indexes %v lines %q, want only the new line under index %d", indexes, lines, before.NextSegment)
	}
}

func TestRegisterAll_MakesNoEntryForASessionFileWhoseEntryStandsInAnyProject(t *testing.T) {
	for _, tc := range []struct {
		name    string
		another string
		copied  bool
	}{
		{"another project, the same path", otherProject, false},
		{"another project, a copy at another path", otherProject, true},
		{"the same project, a copy at another path", project, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAdvancing(t)
			path := mainPath(t)
			before := readOneLine(t, a, path)
			again := path
			if tc.copied {
				again = filepath.Join(t.TempDir(), sessionID+".jsonl")
				writeFile(t, again, assistantLine("m1", 0, "one"))
			}

			mustRegister(t, a.registry, tc.another, again)

			if _, ok, err := a.registry.File(tc.another, again); err != nil || ok {
				t.Errorf("entry of %s in %s = %v, %v, want none", again, tc.another, ok, err)
			}
			if f := a.entry(path); !sameFile(f, before) {
				t.Errorf("entry of the file at its path = %+v, want it as it was: %+v", f, before)
			}
		})
	}
}

func otherEntryFileOf(dir, path string) string {
	return filepath.Join(dir, otherProject, digestOf(path)+".json")
}

// placeEntry puts an unread entry for path in projectIDHash, whatever
// other entry stands for its session file: no registration makes a
// second one.
func placeEntry(t *testing.T, a *advancing, projectIDHash, path string) {
	t.Helper()
	if err := a.registry.SetGaps(projectIDHash, follow.Gaps{}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(a.dir, projectIDHash), 0o700); err != nil {
		t.Fatal(err)
	}
	entry := fmt.Appendf(nil, `{"path":%q,"inode":0,"size":0,"offset":0,"next_segment":0,"message_ids":[]}`, path)
	if err := follow.PlaceNew(filepath.Join(a.dir, projectIDHash, digestOf(path)+".json"), entry); err != nil {
		t.Fatal(err)
	}
}

// twoEntriesOfOneSessionFile puts, in each project, an entry of a file
// of the same session at its own path, at the next segments given.
func twoEntriesOfOneSessionFile(t *testing.T, a *advancing, next, otherNext string) (path, otherPath string) {
	t.Helper()
	path, otherPath = mainPath(t), mainPath(t)
	placeEntry(t, a, project, path)
	placeEntry(t, a, otherProject, otherPath)
	writeFile(t, path, assistantLine("m1", 0, "one"))
	writeFile(t, otherPath, assistantLine("m1", 0, "one"))
	setKey(t, entryFileOf(a.dir, path), "next_segment", next)
	setKey(t, otherEntryFileOf(a.dir, otherPath), "next_segment", otherNext)
	return path, otherPath
}

func TestTakeOver_OfTwoMovedEntriesTheOneFurtherOnIsTakenOver(t *testing.T) {
	a := newAdvancing(t)
	path, otherPath := twoEntriesOfOneSessionFile(t, a, "4", "2")
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	moveFile(t, path, moved)
	if err := os.Remove(otherPath); err != nil {
		t.Fatal(err)
	}

	a.register(moved, "")

	if f := a.entry(moved); f.NextSegment != 4 {
		t.Errorf("entry = %+v, want next segment 4, of the entry further on", f)
	}
}

func TestTakeOver_AMovedEntryThisBuildCannotReadIsNotTakenOver(t *testing.T) {
	a := newAdvancing(t)
	path, otherPath := twoEntriesOfOneSessionFile(t, a, "2", "4")
	setKey(t, otherEntryFileOf(a.dir, otherPath), "needs", `["kept-for-later"]`)
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	moveFile(t, path, moved)
	if err := os.Remove(otherPath); err != nil {
		t.Fatal(err)
	}

	a.register(moved, "")

	if f := a.entry(moved); f.NextSegment != 2 {
		t.Errorf("entry = %+v, want next segment 2, of the entry this build reads", f)
	}
}

func TestTakeOver_TheNewEntryCarriesNoneOfWhatTheMovedEntryNoticed(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	readOneLine(t, a, path)
	setKey(t, entryFileOf(a.dir, path), "signals", `{"assistant_lines_without_message_id":1}`)
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	moveFile(t, path, moved)

	a.register(moved, "")

	if signals := keysOf(t, entryFileOf(a.dir, moved))["signals"]; signals != nil {
		t.Errorf("new entry signals = %s, want none: the project file counts them", signals)
	}
	if signals, err := signalsOf(a.registry); err != nil || signals.AssistantLinesWithoutMessageID != 1 {
		t.Errorf("project signals = %+v, %v, want the moved entry's counted once", signals, err)
	}
}

func TestTakeOver_AMovedEntryWinsOverAKeptCursor(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	readOneLine(t, a, path)
	setKey(t, entryFileOf(a.dir, path), "next_segment", "3")
	writeFile(t, keptFileOf(a.dir, sessionID, ""), `{"inode":0,"size":0,"offset":0,"next_segment":1,"message_ids":[]}`)
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	moveFile(t, path, moved)

	a.register(moved, "")

	if f := a.entry(moved); f.NextSegment != 3 {
		t.Errorf("entry = %+v, want next segment 3, of the moved entry", f)
	}
}

func BenchmarkRegisterAll_ANewSessionFile(b *testing.B) {
	for _, size := range []struct {
		name           string
		entries, perID int
	}{
		{"entries=0", 0, 0},
		{"entries=2400", 2400, 1},
		{"entries=1000/ids=120000", 1000, 120},
	} {
		b.Run(size.name, func(b *testing.B) {
			dir := b.TempDir()
			r := follow.Open(dir)
			if err := r.RegisterAll(project, []string{filepath.Join(dir, "seed.jsonl")}, ""); err != nil {
				b.Fatal(err)
			}
			sessions := b.TempDir()
			for i := range size.entries {
				session := filepath.Join(sessions, fmt.Sprintf("s%02d.jsonl", i%30))
				path := filepath.Join(strings.TrimSuffix(session, ".jsonl"), "subagents", fmt.Sprintf("agent-%04d.jsonl", i))
				ids := make([]string, size.perID)
				for j := range ids {
					ids[j] = fmt.Sprintf("msg_01%022d", i*size.perID+j)
				}
				data, err := json.Marshal(map[string]any{"path": path, "inode": 7, "size": 10, "offset": 10, "next_segment": 1, "message_ids": ids})
				if err != nil {
					b.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, project, digestOf(path)+".json"), data, 0o600); err != nil {
					b.Fatal(err)
				}
			}
			fresh := b.TempDir()
			i := 0
			for b.Loop() {
				path := filepath.Join(fresh, fmt.Sprintf("new-%d.jsonl", i))
				i++
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					b.Fatal(err)
				}
				if err := r.RegisterAll(project, []string{path}, ""); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
