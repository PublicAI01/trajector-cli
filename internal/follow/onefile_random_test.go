package follow_test

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/follow"
)

// wanderer is one session file that moves among three directories and
// leaves links behind, while hooks name it, sweeps read it and doctor
// settles its entries.
type wanderer struct {
	a       *advancing
	random  *rand.Rand
	paths   []string
	at      int
	written []string
	steps   []string
}

func (w *wanderer) stepf(format string, args ...any) {
	w.steps = append(w.steps, fmt.Sprintf(format, args...))
}

func (w *wanderer) other() int { return (w.at + 1 + w.random.IntN(len(w.paths)-1)) % len(w.paths) }

func (w *wanderer) write() {
	line := assistantLine(fmt.Sprintf("m%d", len(w.written)), 0, fmt.Sprintf("turn %d", len(w.written)))
	w.written = append(w.written, line)
	appendFile(w.a.t, w.paths[w.at], line)
	w.stepf("write")
}

func (w *wanderer) move() {
	to := w.other()
	_ = os.Remove(w.paths[to])
	moveFile(w.a.t, w.paths[w.at], w.paths[to])
	w.stepf("move %d to %d", w.at, to)
	w.at = to
}

func (w *wanderer) link() {
	to, link, kind := w.other(), os.Symlink, "symlink"
	if w.random.IntN(2) == 0 {
		link, kind = os.Link, "link"
	}
	_ = os.Remove(w.paths[to])
	if err := link(w.paths[w.at], w.paths[to]); err != nil {
		w.a.t.Fatal(err)
	}
	w.stepf("%s %d to %d", kind, to, w.at)
}

func (w *wanderer) unlink() {
	to := w.other()
	_ = os.Remove(w.paths[to])
	w.stepf("unlink %d", to)
}

func (w *wanderer) hook() {
	path := w.paths[w.at]
	if other := w.paths[w.other()]; w.random.IntN(4) == 0 {
		if _, err := os.Stat(other); err == nil {
			path = other
		}
	}
	w.stepf("hook %d", slices.Index(w.paths, path))
	w.a.register(path, "")
	if _, held, ok := w.a.registry.Holder(project, path); ok {
		w.a.reader.Advance(held)
	}
}

func (w *wanderer) sweep() {
	w.stepf("sweep")
	files, err := w.a.registry.Files(project)
	if err != nil {
		w.a.t.Fatal(err)
	}
	for _, f := range files {
		w.a.reader.Advance(f.Path)
	}
}

func (w *wanderer) doctor() {
	w.stepf("doctor")
	if _, err := w.a.registry.Prune(project, time.Now(), func(int) bool { return false }); err != nil {
		w.a.t.Fatal(err)
	}
	w.a.leaveOneOfEach()
}

func TestRegistry_AFileThatMovesAndLeavesLinksKeepsOneEntryAndIsSentOnce(t *testing.T) {
	requireSessionSources(t)
	for seed := range uint64(40) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			a := newAdvancing(t)
			w := &wanderer{a: a, random: rand.New(rand.NewPCG(seed, 36))}
			base := t.TempDir()
			for _, dir := range []string{"a", "b", "c"} {
				path := filepath.Join(base, dir, sessionID+".jsonl")
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				w.paths = append(w.paths, path)
			}
			writeFile(t, w.paths[0], "")
			follow.BeforeTakingUp(t, func(string) {
				switch w.random.IntN(3) {
				case 0:
					w.link()
				case 1:
					w.unlink()
				}
			})
			steps := []func(){w.write, w.write, w.move, w.link, w.unlink, w.hook, w.hook, w.sweep, w.doctor}
			for range 40 {
				a.answer = follow.Stored
				if w.random.IntN(4) == 0 {
					a.answer = follow.NotStored
				}
				steps[w.random.IntN(len(steps))]()
				if paths, err := registeredPaths(a.registry); err != nil || len(paths) > 1 {
					t.Fatalf("Contents().Paths = %q, %v, want one at most, after %q", paths, err, w.steps)
				}
			}
			a.answer = follow.Stored
			w.write()
			for range 3 {
				a.register(w.paths[w.at], "")
				a.reader.Advance(w.paths[w.at])
			}

			under := map[int]string{}
			var sent strings.Builder
			for _, res := range a.handed {
				for _, s := range res.Segments {
					if was, ok := under[s.SegmentIndex]; ok && was != s.Lines {
						t.Errorf("index %d given to %q and to %q, after %q", s.SegmentIndex, was, s.Lines, w.steps)
					}
					under[s.SegmentIndex] = s.Lines
					sent.WriteString(s.Lines)
				}
			}
			for _, line := range w.written {
				if !strings.Contains(sent.String(), line) {
					t.Errorf("never handed %q, after %q", line, w.steps)
				}
			}
		})
	}
}
