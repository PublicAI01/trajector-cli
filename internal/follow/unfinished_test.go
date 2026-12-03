package follow_test

import (
	"testing"

	"github.com/PublicAI01/trajector-cli/internal/follow"
)

func (a *advancing) unfinished() string {
	a.t.Helper()
	c, err := a.registry.Contents(project)
	if err != nil {
		a.t.Fatal(err)
	}
	return c.Unfinished
}

func TestReader_MarksTheProjectUnfinishedOnlyWhenTheStoreHasNoRoom(t *testing.T) {
	for _, tt := range []struct {
		name   string
		answer follow.Storing
		want   bool
	}{
		{"no room", follow.Held, true},
		{"paused", follow.Paused, false},
		{"not stored", follow.NotStored, false},
		{"stored", follow.Stored, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := newAdvancing(t)
			path := mainPath(t)
			writeFile(t, path, assistantLine("m1", 0, "hello"))
			a.register(path, "")

			a.answer = tt.answer
			a.reader.Advance(path)
			if got := a.unfinished() != ""; got != tt.want {
				t.Errorf("unfinished after a read the store answered %v = %v, want %v", tt.answer, got, tt.want)
			}
		})
	}
}

func TestReadThrough_TakesAwayOnlyTheMarkItWasGiven(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	writeFile(t, path, assistantLine("m1", 0, "hello"))
	a.register(path, "")
	a.answer = follow.Held
	a.reader.Advance(path)
	first := a.unfinished()
	if first == "" {
		t.Fatal("no unfinished mark after a read the store had no room for")
	}

	a.reader.Advance(path)
	if err := a.registry.ReadThrough(project, first); err != nil {
		t.Fatal(err)
	}
	if a.unfinished() == "" {
		t.Error("a reading begun before the latest refusal took the mark away, want it kept")
	}

	latest := a.unfinished()
	if err := a.registry.ReadThrough(project, latest); err != nil {
		t.Fatal(err)
	}
	if a.unfinished() != "" {
		t.Error("the mark stays after a reading begun after it went to its end")
	}
	if err := a.registry.ReadThrough(project, latest); err != nil {
		t.Errorf("ReadThrough of a project with no mark = %v, want nil", err)
	}
}

func TestUnfinishedMark_IsNoEntryAndLeavesWithTheRegistry(t *testing.T) {
	a := newAdvancing(t)
	path := mainPath(t)
	writeFile(t, path, assistantLine("m1", 0, "hello"))
	a.register(path, "")
	a.answer = follow.Held
	a.reader.Advance(path)

	c, err := a.registry.Contents(project)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Files) != 1 || len(c.Paths) != 1 || c.Unreadable != 0 {
		t.Errorf("contents = %+v, want the one entry and nothing unreadable", c)
	}
	if err := a.registry.Unregister(project); err != nil {
		t.Fatal(err)
	}
	if a.unfinished() != "" {
		t.Error("the unfinished mark outlived the registry")
	}
}
