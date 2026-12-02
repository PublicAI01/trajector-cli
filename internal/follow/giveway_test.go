package follow_test

import (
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
	mustRegister(t, a.registry, otherProject, path)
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
		mustRegister(t, a.registry, otherProject, path)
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
