package follow_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/PublicAI01/trajector-cli/internal/follow"
)

// readByBoth registers path in project and in otherProject, writes
// one line a turn, and has project read the first outer turns and
// otherProject the first other turns, each as the turn is written. It
// returns both entries.
func readByBoth(t *testing.T, a *advancing, path string, outer, other int) (follow.File, follow.File) {
	t.Helper()
	mustRegister(t, a.registry, project, path)
	placeEntry(t, a, otherProject, path)
	writeFile(t, path, "")
	a.answer = follow.Stored
	for i := range max(outer, other) {
		appendFile(t, path, assistantLine("m"+string(rune('a'+i)), 0, "turn"))
		if i < outer {
			a.reader.Advance(path)
		}
		if i < other {
			a.otherReader().Advance(path)
		}
	}
	return a.entry(path), a.otherEntry(path)
}

func (a *advancing) otherEntry(path string) follow.File {
	a.t.Helper()
	files, err := a.registry.Files(otherProject)
	if err != nil {
		a.t.Fatal(err)
	}
	for _, f := range files {
		if f.Path == path {
			return f
		}
	}
	a.t.Fatalf("registry of the other project = %+v, want an entry for %q", files, path)
	return follow.File{}
}

func (a *advancing) giveWay() int {
	a.t.Helper()
	removed, err := a.registry.GiveWay(project, []string{otherProject})
	if err != nil {
		a.t.Fatal(err)
	}
	return removed
}

func TestGiveWay_LeavesTheNearerEntryGoingOnFromTheCursorThatReadFurther(t *testing.T) {
	for _, tc := range []struct {
		name         string
		outer, other int
	}{
		{"the outer entry read further", 3, 1},
		{"the nearer entry read further", 1, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAdvancing(t)
			path := mainPath(t)
			outer, other := readByBoth(t, a, path, tc.outer, tc.other)
			further := outer
			if other.NextSegment > outer.NextSegment {
				further = other
			}

			if removed := a.giveWay(); removed != 1 {
				t.Errorf("GiveWay removed %d entries, want 1", removed)
			}

			if files, _ := a.registry.Files(project); len(files) != 0 {
				t.Errorf("outer registry = %+v, want nothing", files)
			}
			got := a.otherEntry(path)
			if got.NextSegment != further.NextSegment || got.Offset != further.Offset || got.Subpath != other.Subpath {
				t.Errorf("nearer entry = %+v, want the cursor of %+v", got, further)
			}
			appendFile(t, path, assistantLine("next", 0, "after"))
			n := len(a.handed)
			a.otherReader().Advance(path)
			if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{further.NextSegment}) || len(lines) != 1 {
				t.Errorf("after GiveWay the nearer entry sent indexes %v with %d line(s), want [%d] with the one new line", indexes, len(lines), further.NextSegment)
			}
		})
	}
}

func TestGiveWay_LeavesAPairEitherOfWhichAReaderHoldsToTheNextCall(t *testing.T) {
	for _, held := range []string{project, otherProject} {
		t.Run(held, func(t *testing.T) {
			a := newAdvancing(t)
			path := mainPath(t)
			outer, other := readByBoth(t, a, path, 3, 1)
			release := follow.HoldEntry(t, a.registry, held, path)

			if removed := a.giveWay(); removed != 0 {
				t.Errorf("GiveWay removed %d entries while a reader held one, want none", removed)
			}
			if got := a.entry(path); got.NextSegment != outer.NextSegment {
				t.Errorf("outer entry = %+v, want it as it was", got)
			}
			if got := a.otherEntry(path); got.NextSegment != other.NextSegment || got.Offset != other.Offset {
				t.Errorf("nearer entry = %+v, want it as it was", got)
			}

			release()
			if removed := a.giveWay(); removed != 1 {
				t.Errorf("GiveWay once the reader let go removed %d entries, want 1", removed)
			}
			if got := a.otherEntry(path); got.NextSegment != outer.NextSegment {
				t.Errorf("nearer entry = %+v, want next segment %d", got, outer.NextSegment)
			}
		})
	}
}

func TestGiveWay_LeavesAnEntryWithNoEntryOfItsPathInANearerProject(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	a.register(path, "")

	if removed := a.giveWay(); removed != 0 {
		t.Errorf("GiveWay removed %d entries, want none", removed)
	}
	a.entry(path)
}

func TestGiveWay_RemovesTheOuterEntryOfAPairBeforeItTurnsToTheNext(t *testing.T) {
	a := newAdvancing(t)
	paths := []string{mainPath(t), filepath.Join(t.TempDir(), "sid-second.jsonl")}
	for i, path := range paths {
		mustRegister(t, a.registry, project, path)
		placeEntry(t, a, otherProject, path)
		writeFile(t, path, assistantLine("m1", 0, "one"))
		setKey(t, entryFileOf(a.dir, path), "next_segment", strconv.Itoa(3+2*i))
		setKey(t, otherEntryFileOf(a.dir, path), "next_segment", strconv.Itoa(1+i))
	}
	var twice []string
	follow.BeforeHandingOver(t, func(string) {
		outer, _ := a.registry.Files(project)
		inner, _ := a.registry.Files(otherProject)
		for _, o := range outer {
			for _, i := range inner {
				if o.Path == i.Path && o.NextSegment == i.NextSegment {
					twice = append(twice, fmt.Sprintf("%s at %d", filepath.Base(o.Path), o.NextSegment))
				}
			}
		}
	})

	if removed := a.giveWay(); removed != 2 {
		t.Errorf("GiveWay removed %d entries, want 2", removed)
	}

	if len(twice) != 0 {
		t.Errorf("between two pairs, entries of one file in both projects went on from one cursor: %v", twice)
	}
}

func TestGiveWay_GoesOnPastTheIndexOfABoundTheEntryThatLeavesItsCursorBehindStillHolds(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	outer, other := readByBoth(t, a, path, 2, 1)
	k := outer.NextSegment
	setKey(t, otherEntryFileOf(a.dir, path), "next_segment", strconv.Itoa(k))
	setKey(t, otherEntryFileOf(a.dir, path), "bound", fmt.Sprintf(`{"offset":%d,"segment":%d,"end":%d}`, other.Offset, k, outer.Offset))

	if removed := a.giveWay(); removed != 1 {
		t.Errorf("GiveWay removed %d entries, want 1", removed)
	}

	appendFile(t, path, assistantLine("next", 0, "after"))
	n := len(a.handed)
	a.otherReader().Advance(path)
	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{k + 1}) || len(lines) != 1 {
		t.Errorf("after GiveWay the nearer entry sent indexes %v with %d line(s), want [%d] with the one new line", indexes, len(lines), k+1)
	}
}

func TestGiveWay_KeepsABoundOfTheEntryThatReadFurtherPastEveryIndexOfTheOther(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	outer, _ := readByBoth(t, a, path, 2, 1)
	appendFile(t, path, assistantLine("stored", 0, "stored before the cursor moved"))
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	setKey(t, entryFileOf(a.dir, path), "bound", fmt.Sprintf(`{"offset":%d,"segment":%d,"end":%d}`, outer.Offset, outer.NextSegment, info.Size()))

	a.giveWay()

	n := len(a.handed)
	a.otherReader().Advance(path)
	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{outer.NextSegment}) || len(lines) != 1 {
		t.Errorf("after GiveWay the nearer entry sent indexes %v with %d line(s), want the bounded line again under [%d]", indexes, len(lines), outer.NextSegment)
	}
}

func TestGiveWay_WritesNothingThatCanFailBetweenTheEntryThatStaysAndTheRemovalOfTheOther(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	readByBoth(t, a, path, 2, 1)
	setKey(t, entryFileOf(a.dir, path), "signals", `{"incomplete_segments":1}`)
	follow.BeforeHandingOver(t, func(string) {
		if err := os.WriteFile(projectFileOf(a.dir), []byte("not a project file"), 0o600); err != nil {
			t.Fatal(err)
		}
	})

	_, _ = a.registry.GiveWay(project, []string{otherProject})

	if _, err := os.Stat(entryFileOf(a.dir, path)); os.IsNotExist(err) {
		return
	}
	outer, inner := keysOf(t, entryFileOf(a.dir, path)), keysOf(t, otherEntryFileOf(a.dir, path))
	if string(outer["offset"]) == string(inner["offset"]) && string(outer["next_segment"]) == string(inner["next_segment"]) {
		t.Errorf("both entries of %s stand at offset %s, next segment %s", filepath.Base(path), outer["offset"], outer["next_segment"])
	}
}

// readAtTwoPaths has one session file read through two entries of
// project, each at its own path, link making the second: one turn a
// line, the first turns read at path and the first linkedTurns at
// linked. It returns both entries.
func readAtTwoPaths(t *testing.T, a *advancing, link func(path, linked string) error, turns, linkedTurns int) (first, second follow.File) {
	t.Helper()
	requireSessionSources(t)
	path, linked := mainPath(t), mainPath(t)
	writeFile(t, path, "")
	if err := link(path, linked); err != nil {
		t.Fatal(err)
	}
	placeEntry(t, a, project, path)
	placeEntry(t, a, project, linked)
	a.answer = follow.Stored
	for i := range max(turns, linkedTurns) {
		appendFile(t, path, assistantLine("m"+string(rune('a'+i)), 0, "turn"))
		if i < turns {
			a.reader.Advance(path)
		}
		if i < linkedTurns {
			a.reader.Advance(linked)
		}
	}
	return a.entry(path), a.entry(linked)
}

func (a *advancing) leaveOneOfEach() int {
	a.t.Helper()
	removed, err := a.registry.LeaveOneOfEach(project)
	if err != nil {
		a.t.Fatal(err)
	}
	return removed
}

func TestLeaveOneOfEach_KeepsTheEntryOfOneFileAtTwoPathsThatGaveOutMoreIndexes(t *testing.T) {
	for _, tc := range []struct {
		name               string
		link               func(path, linked string) error
		turns, linkedTurns int
	}{
		{"a symbolic link behind", os.Symlink, 3, 1},
		{"a symbolic link ahead", os.Symlink, 1, 3},
		{"a hard link behind", os.Link, 3, 1},
		{"a hard link ahead", os.Link, 1, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAdvancing(t)
			first, second := readAtTwoPaths(t, a, tc.link, tc.turns, tc.linkedTurns)
			further, behind := first, second
			if second.NextSegment > first.NextSegment {
				further, behind = second, first
			}

			if removed := a.leaveOneOfEach(); removed != 1 {
				t.Errorf("LeaveOneOfEach removed %d entries, want 1", removed)
			}

			if paths, err := registeredPaths(a.registry); err != nil || !slices.Equal(paths, []string{further.Path}) {
				t.Errorf("Contents().Paths = %q, %v, want only %q", paths, err, further.Path)
			}
			last := assistantLine("m-last", 0, "last")
			appendFile(t, further.Path, last)
			a.register(behind.Path, "")
			n := len(a.handed)
			a.reader.Advance(behind.Path)
			a.reader.Advance(further.Path)
			if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{further.NextSegment}) || !slices.Equal(lines, []string{last}) {
				t.Errorf("handed after: indexes %v lines %q, want only the new line under index %d", indexes, lines, further.NextSegment)
			}
		})
	}
}

func TestLeaveOneOfEach_LeavesTwoCopiesOfASessionFile(t *testing.T) {
	a := newAdvancing(t)
	copied := func(_, linked string) error { return os.WriteFile(linked, nil, 0o600) }
	readAtTwoPaths(t, a, copied, 3, 1)

	if removed := a.leaveOneOfEach(); removed != 0 {
		t.Errorf("LeaveOneOfEach removed %d entries of two files, want none", removed)
	}
}

func TestLeaveOneOfEach_LeavesAPairEitherOfWhichAReaderHoldsToTheNextCall(t *testing.T) {
	for _, held := range []string{"the entry that stays", "the entry that leaves"} {
		t.Run(held, func(t *testing.T) {
			a := newAdvancing(t)
			further, behind := readAtTwoPaths(t, a, os.Symlink, 3, 1)
			path := further.Path
			if held == "the entry that leaves" {
				path = behind.Path
			}
			release := follow.HoldEntry(t, a.registry, project, path)

			if removed := a.leaveOneOfEach(); removed != 0 {
				t.Errorf("LeaveOneOfEach removed %d entries while a reader held one, want none", removed)
			}

			release()
			if removed := a.leaveOneOfEach(); removed != 1 {
				t.Errorf("LeaveOneOfEach once the reader let go removed %d entries, want 1", removed)
			}
		})
	}
}

func TestLeaveOneOfEach_KeepsWhatTheEntryThatLeavesNoticed(t *testing.T) {
	a := newAdvancing(t)
	_, behind := readAtTwoPaths(t, a, os.Symlink, 3, 1)
	setKey(t, entryFileOf(a.dir, behind.Path), "signals", `{"assistant_lines_without_message_id":1}`)

	a.leaveOneOfEach()

	if signals, err := signalsOf(a.registry); err != nil || signals.AssistantLinesWithoutMessageID != 1 {
		t.Errorf("project signals = %+v, %v, want those of the entry that left", signals, err)
	}
}

func TestLeaveOneOfEach_LeavesTheEntriesOfOneSessionUnderOnePath(t *testing.T) {
	for _, tc := range []struct {
		name               string
		turns, linkedTurns int
	}{
		{"main file further at the first path", 3, 1},
		{"main file further at the second path", 1, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireSessionSources(t)
			a := newAdvancing(t)
			a.answer = follow.Stored
			dir, linkedDir := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")
			main, linked := filepath.Join(dir, sessionID+".jsonl"), filepath.Join(linkedDir, sessionID+".jsonl")
			agent, linkedAgent := agentPath(main, "subagents"), agentPath(linked, "subagents")
			writeFile(t, main, "")
			writeFile(t, agent, assistantLine("a1", 0, "agent"))
			if err := os.Symlink(dir, linkedDir); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{main, linked, agent, linkedAgent} {
				placeEntry(t, a, project, path)
			}
			for i := range 3 {
				appendFile(t, main, assistantLine("m"+string(rune('a'+i)), 0, "turn"))
				if i < tc.turns {
					a.reader.Advance(main)
				}
				if i < tc.linkedTurns {
					a.reader.Advance(linked)
				}
			}
			a.reader.Advance(agent)

			if removed := a.leaveOneOfEach(); removed != 2 {
				t.Errorf("LeaveOneOfEach removed %d entries, want 2", removed)
			}

			paths, err := registeredPaths(a.registry)
			if err != nil || len(paths) != 2 {
				t.Fatalf("Contents().Paths = %q, %v, want two", paths, err)
			}
			at := main
			if slices.Contains(paths, linked) {
				at = linked
			}
			if f := a.entry(at); f.NextSegment != 3 {
				t.Errorf("next segment of the main file = %d, want 3, past what either entry gave out", f.NextSegment)
			}
			wantReadAsOneSession(t, a, at, at, agentPath(at, "subagents"))
		})
	}
}

func TestLeaveOneOfEach_LeavesOneOfTwoLinksWithACopyBetweenThem(t *testing.T) {
	requireSessionSources(t)
	a := newAdvancing(t)
	base := t.TempDir()
	var paths []string
	for _, dir := range []string{"a", "b", "c"} {
		paths = append(paths, filepath.Join(base, dir, sessionID+".jsonl"))
	}
	writeFile(t, paths[0], assistantLine("m1", 0, "one"))
	writeFile(t, paths[1], assistantLine("m1", 0, "one"))
	writeFile(t, paths[2], "")
	if err := errors.Join(os.Remove(paths[2]), os.Link(paths[0], paths[2])); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		placeEntry(t, a, project, path)
	}

	if removed := a.leaveOneOfEach(); removed != 1 {
		t.Errorf("LeaveOneOfEach removed %d entries, want 1", removed)
	}
}
