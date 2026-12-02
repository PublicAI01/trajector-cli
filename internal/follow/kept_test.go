package follow_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// otherRoot is the root of otherProject.
var otherRoot = func() string {
	abs, err := filepath.Abs(filepath.FromSlash("/q"))
	if err != nil {
		panic(err)
	}
	return abs
}()

func (a *advancing) otherReader() follow.Reader {
	other := a.reader
	other.ProjectIDHash, other.Options = otherProject, follow.ReadOptions{Root: otherRoot}
	return other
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
	if from := keysOf(t, entryFileOf(a.dir, path))["kept_from"]; from != nil {
		t.Errorf("entry kept_from = %s, want no such member in an entry", from)
	}
}

func TestKeptCursor_AnEntryPrunedFromOneProjectIsTakenUpByAnotherAtTheEndOfTheFile(t *testing.T) {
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
	appendFile(t, moved, assistantLine("m2", 0, "written before the other project followed it"))

	mustRegister(t, a.registry, otherProject, moved)
	third := writtenIn(otherRoot, assistantLine("m3", 0, "three"))
	appendFile(t, moved, third)
	n := len(a.handed)
	a.otherReader().Advance(moved)

	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{third}) {
		t.Errorf("handed in the other project: indexes %v lines %q, want only the line written after it took the file up, under index %d", indexes, lines, before.NextSegment)
	}
}

func TestKeptCursor_AnotherProjectSendsNoLineWrittenBeforeTheSessionMovedIntoIt(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	before := readOneLine(t, a, path)
	if err := a.registry.Unregister(project); err != nil {
		t.Fatal(err)
	}
	appendFile(t, path, assistantLine("m2", 0, "written while no project followed it"))
	moved := filepath.Join(t.TempDir(), sessionID+".jsonl")
	moveFile(t, path, moved)
	appendFile(t, moved, relocatedLine(otherRoot))

	mustRegister(t, a.registry, otherProject, moved)
	third := writtenIn(otherRoot, assistantLine("m3", 0, "three"))
	appendFile(t, moved, third)
	n := len(a.handed)
	a.otherReader().Advance(moved)

	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{third}) {
		t.Errorf("handed in the other project: indexes %v lines %q, want only the line written there under index %d", indexes, lines, before.NextSegment)
	}
}

func TestKeptCursor_AnotherProjectStartsAfterTheLastCompleteLine(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	before := readOneLine(t, a, path)
	if err := a.registry.Unregister(project); err != nil {
		t.Fatal(err)
	}
	third := writtenIn(otherRoot, assistantLine("m3", 0, "three"))
	appendFile(t, path, assistantLine("m2", 0, "two")+third[:10])

	mustRegister(t, a.registry, otherProject, path)
	appendFile(t, path, third[10:])
	n := len(a.handed)
	a.otherReader().Advance(path)

	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{before.NextSegment}) || !slices.Equal(lines, []string{third}) {
		t.Errorf("handed in the other project: indexes %v lines %q, want the line it found half written, whole, under index %d", indexes, lines, before.NextSegment)
	}
}

func TestKeptCursor_TheProjectThatKeptItGoesOnFromItAndSendsNoLineAgain(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	writeFile(t, path, userLine(1))
	a.register(path, "")
	a.answer = follow.Stored
	a.reader.Advance(path)
	if err := a.registry.Unregister(project); err != nil {
		t.Fatal(err)
	}
	second := assistantLine("m2", 0, "two")
	appendFile(t, path, second)

	a.register(path, "")
	n := len(a.handed)
	a.reader.Advance(path)

	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{1}) || !slices.Equal(lines, []string{second}) {
		t.Errorf("handed after the project took its cursor up: indexes %v lines %q, want only the new line under index 1", indexes, lines)
	}
}

func TestKeptCursor_AnotherProjectStartsAnAgentFileAtItsEnd(t *testing.T) {
	a := newAdvancing(t)
	agent := agentPath(mainPath(t), "subagents")
	writeFile(t, agent, userLine(1))
	a.register(agent, "")
	a.answer = follow.Stored
	a.reader.Advance(agent)
	if err := a.registry.Unregister(project); err != nil {
		t.Fatal(err)
	}
	appendFile(t, agent, assistantLine("m2", 0, "written while no project followed it"))

	mustRegister(t, a.registry, otherProject, agent)
	third := writtenIn(otherRoot, assistantLine("m3", 0, "three"))
	appendFile(t, agent, third)
	n := len(a.handed)
	a.otherReader().Advance(agent)

	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{1}) || !slices.Equal(lines, []string{third}) {
		t.Errorf("handed in the other project: indexes %v lines %q, want only the line written after it took the file up, under index 1", indexes, lines)
	}
}

func TestKeptCursor_AnotherProjectSnapshotsAMetaFileOnlyOnceItChanges(t *testing.T) {
	a := newAdvancing(t)
	meta := strings.TrimSuffix(agentPath(mainPath(t), "subagents"), ".jsonl") + ".meta.json"
	writeFile(t, meta, `{"agentId":"a1","v":1}`)
	a.register(meta, "")
	a.answer = follow.Stored
	a.reader.Advance(meta)
	if err := a.registry.Unregister(project); err != nil {
		t.Fatal(err)
	}
	writeFile(t, meta, `{"agentId":"a1","v":2}`)

	mustRegister(t, a.registry, otherProject, meta)
	n := len(a.handed)
	a.otherReader().Advance(meta)
	writeFile(t, meta, `{"agentId":"a1","v":3}`)
	a.otherReader().Advance(meta)

	var contents []string
	for _, res := range a.handed[n:] {
		for _, snap := range res.Snapshots {
			contents = append(contents, string(snap.Content))
		}
	}
	if !slices.Equal(contents, []string{`{"agentId":"a1","v":3}`}) {
		t.Errorf("snapshots in the other project = %q, want only the content written after it took the file up", contents)
	}
}

func TestKeptCursor_AnotherProjectMakesNoEntryFromItForAFileThatIsNotThere(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	readOneLine(t, a, path)
	if err := a.registry.Unregister(project); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	mustRegister(t, a.registry, otherProject, path)

	if files, err := a.registry.Files(otherProject); err != nil || len(files) != 0 {
		t.Errorf("Files(other project) = %+v, %v, want no entry while the file is not there", files, err)
	}
	if _, err := os.Stat(keptFileOf(a.dir, sessionID, "")); err != nil {
		t.Errorf("kept cursor: stat = %v, want it kept for when the file is there", err)
	}
}

func TestKeptCursor_AnotherProjectTakesNoIndexTheStoreMayHoldAlready(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	writeFile(t, path, assistantLine("m1", 0, "one"))
	a.register(path, "")
	a.answer = follow.NotStored
	a.reader.Advance(path)
	if err := a.registry.Unregister(project); err != nil {
		t.Fatal(err)
	}

	mustRegister(t, a.registry, otherProject, path)
	second := writtenIn(otherRoot, assistantLine("m2", 0, "two"))
	appendFile(t, path, second)
	a.answer = follow.Stored
	n := len(a.handed)
	a.otherReader().Advance(path)

	if indexes, lines := a.handedSince(n); !slices.Equal(indexes, []int{1}) || !slices.Equal(lines, []string{second}) {
		t.Errorf("handed in the other project: indexes %v lines %q, want only the line written there under index 1", indexes, lines)
	}
}

func TestKeptCursor_IsNotReplacedByOneThatReadLessFar(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	readOneLine(t, a, path)
	appendFile(t, path, assistantLine("m2", 0, "two"))
	a.reader.Advance(path)
	copied := filepath.Join(t.TempDir(), sessionID+".jsonl")
	writeFile(t, copied, assistantLine("m1", 0, "one"))
	mustRegister(t, a.registry, otherProject, copied)
	a.otherReader().Advance(copied)

	if err := a.registry.Unregister(project); err != nil {
		t.Fatal(err)
	}
	if err := a.registry.Unregister(otherProject); err != nil {
		t.Fatal(err)
	}

	if next := string(keysOf(t, keptFileOf(a.dir, sessionID, ""))["next_segment"]); next != "2" {
		t.Errorf("kept next_segment = %s, want 2, the furthest of the two entries", next)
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
	if from := string(keys["kept_from"]); from != `"`+project+`"` {
		t.Errorf("kept cursor kept_from = %s, want the project that kept it", from)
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
	a.register(path, "")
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
		a.register(path, "")
		writeFile(t, path, assistantLine("m1", 0, "one"))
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
