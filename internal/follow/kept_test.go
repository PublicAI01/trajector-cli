package follow_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/follow"
)

const otherProject = "4567cdef"

func keptFileOf(dir, sessionID, file string) string {
	return filepath.Join(dir, "cursors", digestOf(sessionID+"\x00"+file)+".json")
}

func moveFile(t *testing.T, from, to string) {
	t.Helper()
	requireSessionSources(t)
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func (a *advancing) handedSince(n int) (indexes []int, lines []string) {
	a.t.Helper()
	for _, res := range a.handed[n:] {
		for _, seg := range res.Segments {
			indexes = append(indexes, seg.SegmentIndex)
		}
		lines = append(lines, segmentLines(a.t, res)...)
	}
	return indexes, lines
}

func readOneLine(t *testing.T, a *advancing, path string) follow.File {
	t.Helper()
	first := assistantLine("m1", 0, "one")
	writeFile(t, path, first)
	a.register(path, "")
	a.answer = follow.Stored
	a.reader.Advance(path)
	return a.entry(path)
}

func TestKeptCursor_AnEntryTheReaderDropsIsTakenUpWhenItsFileComesBack(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	before := readOneLine(t, a, path)
	away := filepath.Join(t.TempDir(), "away.jsonl")
	moveFile(t, path, away)

	a.reader.Advance(path)

	if stored := a.stored(); len(stored) != 0 {
		t.Fatalf("project directory holds %v, want the entry gone with the file", stored)
	}
	keys := keysOf(t, keptFileOf(a.dir, sessionID, ""))
	if keys["path"] != nil || string(keys["next_segment"]) != "1" {
		t.Errorf("kept cursor = %v, want the cursor without its path", keys)
	}

	moveFile(t, away, path)
	second := assistantLine("m2", 0, "two")
	appendFile(t, path, second)
	a.register(path, "sub")
	n := len(a.handed)
	a.reader.Advance(path)

	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{second}) {
		t.Errorf("handed after the file came back: indexes %v lines %q, want only the new line under index %d", indexes, lines, before.NextSegment)
	}
	if f := a.entry(path); f.Subpath != "sub" {
		t.Errorf("entry = %+v, want the subpath of the registration", f)
	}
	if _, err := os.Stat(keptFileOf(a.dir, sessionID, "")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("kept cursor after it was taken up: stat = %v, want it gone", err)
	}
}

func TestKeptCursor_AnEntryPrunedFromOneProjectIsTakenUpByAnotherAtANewPath(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	before := readOneLine(t, a, path)
	if err := a.registry.Warm(project, path, 0, longAgo); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	moveFile(t, path, moved)
	if removed := prune(t, a.registry); removed != 1 {
		t.Fatalf("Prune() removed %d entries, want 1", removed)
	}

	second := assistantLine("m2", 0, "two")
	appendFile(t, moved, second)
	mustRegister(t, a.registry, otherProject, moved)
	other := a.reader
	other.ProjectIDHash = otherProject
	n := len(a.handed)
	other.Advance(moved)

	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{second}) {
		t.Errorf("handed in the other project: indexes %v lines %q, want only the new line under index %d", indexes, lines, before.NextSegment)
	}
}

func TestKeptCursor_AnotherFileTakingItUpIsReadFromItsStartUnderNewIndexesWithoutWhatWasSent(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	before := readOneLine(t, a, path)
	opening, second := assistantLine("m0", 0, "zero"), assistantLine("m2", 0, "two")
	another := filepath.Join(t.TempDir(), "another.jsonl")
	writeFile(t, another, opening+assistantLine("m1", 0, "one")+second)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	a.reader.Advance(path)

	moveFile(t, another, path)
	a.register(path, "")
	n := len(a.handed)
	a.reader.Advance(path)

	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{opening, second}) {
		t.Errorf("handed for the new file: indexes %v lines %q, want the lines not sent before under index %d", indexes, lines, before.NextSegment)
	}
}

func TestKeptCursor_KeepsTheReadersStateAndNoneOfWhatNamesThePathOrWasCounted(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	readOneLine(t, a, path)
	entry := entryFileOf(a.dir, path)
	setKey(t, entry, "subpath", `"was"`)
	setKey(t, entry, "outside", "true")
	setKey(t, entry, "before_rewrite", `["m0"]`)
	setKey(t, entry, "bound", `{"offset":0,"segment":0,"end":1}`)
	setKey(t, entry, "signals", `{"assistant_lines":3,"assistant_lines_without_message_id":1}`)
	setKey(t, entry, "a_later_key", `"kept"`)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	a.reader.Advance(path)

	keys := keysOf(t, keptFileOf(a.dir, sessionID, ""))
	for _, gone := range []string{"path", "subpath", "signals"} {
		if keys[gone] != nil {
			t.Errorf("kept cursor holds %s = %s, want it left out", gone, keys[gone])
		}
	}
	for _, kept := range []string{"outside", "before_rewrite", "bound", "a_later_key", "message_ids", "inode", "offset"} {
		if keys[kept] == nil {
			t.Errorf("kept cursor = %v, want %s kept", keys, kept)
		}
	}
	if signals, err := signalsOf(a.registry); err != nil || signals.AssistantLinesWithoutMessageID != 1 {
		t.Errorf("project signals = %+v, %v, want the removed entry's counted once", signals, err)
	}
}

func TestKeptCursor_IsNotKeptForAnEntryNotRemovedAndNotTakenUpByOneThatStands(t *testing.T) {
	a := newAdvancing(t)
	sessions := t.TempDir()
	later, broken := filepath.Join(sessions, "later.jsonl"), filepath.Join(sessions, "broken.jsonl")
	mustRegister(t, a.registry, project, later, broken)
	for _, path := range []string{later, broken} {
		if err := a.registry.Warm(project, path, 0, longAgo); err != nil {
			t.Fatal(err)
		}
	}
	setKey(t, entryFileOf(a.dir, later), "needs", `["a-later-build"]`)
	writeFile(t, entryFileOf(a.dir, broken), `{"path":`)

	prune(t, a.registry)

	if _, err := os.Stat(filepath.Join(a.dir, "cursors")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("cursors directory: stat = %v, want none kept for entries left in place", err)
	}

	path := mainPath(t)
	mustRegister(t, a.registry, otherProject, path)
	readOneLine(t, a, path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	a.reader.Advance(path)
	kept := snap(t, keptFileOf(a.dir, sessionID, ""))

	mustRegister(t, a.registry, otherProject, path)

	if f, ok, err := a.registry.File(otherProject, path); err != nil || !ok || f.NextSegment != 0 || f.Offset != 0 {
		t.Errorf("standing entry = %+v, %v, %v, want it as it was", f, ok, err)
	}
	if !kept.same(t, keptFileOf(a.dir, sessionID, "")) {
		t.Error("kept cursor changed, want it left for an entry made later")
	}
}

func TestPrune_RemovesTheCursorsKeptFor30DaysAndWhatACutShortKeepLeft(t *testing.T) {
	a := newAdvancing(t)
	sessions := t.TempDir()
	old, recent := filepath.Join(sessions, "old.jsonl"), filepath.Join(sessions, "recent.jsonl")
	for _, path := range []string{old, recent} {
		writeFile(t, path, userLine(1))
		a.register(path, "")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		a.reader.Advance(path)
	}
	now := time.Now()
	age := func(file string, by time.Duration) {
		if err := os.Chtimes(file, now.Add(-by), now.Add(-by)); err != nil {
			t.Fatal(err)
		}
	}
	oldKept, recentKept := keptFileOf(a.dir, "old", ""), keptFileOf(a.dir, "recent", "")
	age(oldKept, 30*24*time.Hour)
	age(recentKept, 30*24*time.Hour-time.Minute)
	temp := oldKept + ".tmp-123"
	writeFile(t, temp, "{")
	age(temp, time.Minute)

	if _, err := a.registry.Prune(project, now, noProcess); err != nil {
		t.Fatal(err)
	}

	for file, want := range map[string]bool{oldKept: false, temp: false, recentKept: true} {
		if _, err := os.Stat(file); (err == nil) != want {
			t.Errorf("%s after Prune: stat = %v, want there = %v", filepath.Base(file), err, want)
		}
	}
}

// A build that does not know kept cursors lists projects as this one
// does: v0.8.0's Registry.Projects is the same function, and passes
// over every directory of the registry root.
func TestKeptCursor_TheirDirectoryIsNoProject(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	readOneLine(t, a, path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	a.reader.Advance(path)
	if _, err := os.Stat(keptFileOf(a.dir, sessionID, "")); err != nil {
		t.Fatal(err)
	}

	projects, err := a.registry.Projects()

	if err != nil || !slices.Equal(projects, []string{project}) {
		t.Errorf("Projects() = %q, %v, want only %q", projects, err, project)
	}
	if _, dirs := names(t, a.dir); !slices.Contains(dirs, "cursors") {
		t.Errorf("registry root directories = %q, want cursors among them", dirs)
	}
}

func TestKeptCursor_UnregisterKeepsTheCursorOfEveryEntryWithoutItsPath(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	agent := agentOf(path, "agent-a1.jsonl")
	writeFile(t, agent, assistantLine("a1", 0, "agent"))
	before := readOneLine(t, a, path)
	a.register(agent, "")
	a.reader.Advance(agent)

	if err := a.registry.Unregister(project); err != nil {
		t.Fatal(err)
	}

	if projects, err := a.registry.Projects(); err != nil || len(projects) != 0 {
		t.Errorf("Projects() = %q, %v, want none", projects, err)
	}
	for _, file := range []string{"", "subagents/agent-a1.jsonl"} {
		keys := keysOf(t, keptFileOf(a.dir, sessionID, file))
		if keys["path"] != nil || string(keys["next_segment"]) != "1" {
			t.Errorf("kept cursor of %q = %v, want it without its path", file, keys)
		}
	}

	second := assistantLine("m2", 0, "two")
	appendFile(t, path, second)
	a.register(path, "")
	n := len(a.handed)
	a.reader.Advance(path)
	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{second}) {
		t.Errorf("handed once registered again: indexes %v lines %q, want only the new line under index %d", indexes, lines, before.NextSegment)
	}
}

func TestKeptCursor_ARegistrationKeepsTheCursorsOfADirectoryLeftWithoutItsProjectFile(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	before := readOneLine(t, a, path)
	if err := os.Remove(projectFileOf(a.dir)); err != nil {
		t.Fatal(err)
	}
	second := assistantLine("m2", 0, "two")
	appendFile(t, path, second)

	a.register(path, "")
	n := len(a.handed)
	a.reader.Advance(path)

	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{second}) {
		t.Errorf("handed after the directory was emptied: indexes %v lines %q, want only the new line under index %d", indexes, lines, before.NextSegment)
	}
}

func TestKeptCursor_UnregisterKeepsTheFurthestOfTwoEntriesOfOneSessionFile(t *testing.T) {
	a := newAdvancing(t)
	first, second := mainPath(t), mainPath(t)
	if digestOf(first) > digestOf(second) {
		first, second = second, first
	}
	for path, next := range map[string]string{first: "4", second: "2"} {
		writeFile(t, path, assistantLine("m1", 0, "one"))
		a.register(path, "")
		setKey(t, entryFileOf(a.dir, path), "next_segment", next)
	}

	if err := a.registry.Unregister(project); err != nil {
		t.Fatal(err)
	}

	if next := string(keysOf(t, keptFileOf(a.dir, sessionID, ""))["next_segment"]); next != "4" {
		t.Errorf("kept next_segment = %s, want 4, of the entry further on", next)
	}
}

func TestKeptCursor_AnEntryWhoseCursorCannotBeKeptIsNotRemoved(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	before := readOneLine(t, a, path)
	writeFile(t, filepath.Join(a.dir, "cursors"), "")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	a.reader.Advance(path)

	if f := a.entry(path); !sameFile(f, before) {
		t.Errorf("entry = %+v, want it as it was: %+v", f, before)
	}
}
