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

func TestTakeOver_AnEntryWhoseFileCameBackToItsPathBeforeItWasLockedIsNotTakenOver(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	before := readOneLine(t, a, path)
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	moveFile(t, path, moved)
	follow.BeforeTakingUp(t, func(string) {
		writeFile(t, path, assistantLine("m1", 0, "one"))
	})

	a.register(moved, "")

	if f := a.entry(path); !sameFile(f, before) {
		t.Errorf("entry of the file back at its path = %+v, want it as it was: %+v", f, before)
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

// twoEntriesOfOneSessionFile registers, in each project, a file of the
// same session at its own path, at the next segments given. Each is
// registered before its file is written, so neither registration finds
// the other's file at its path.
func twoEntriesOfOneSessionFile(t *testing.T, a *advancing, next, otherNext string) (path, otherPath string) {
	t.Helper()
	path, otherPath = mainPath(t), mainPath(t)
	mustRegister(t, a.registry, project, path)
	mustRegister(t, a.registry, otherProject, otherPath)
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
