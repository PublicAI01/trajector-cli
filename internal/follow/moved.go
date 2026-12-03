package follow

import (
	"errors"
	"io/fs"
	"os"
)

type movedEntry struct {
	projectIDHash string
	path          string
	nextSegment   int
	atItsPath     bool
}

// movedEntries are the entries, of any project, of the session files at
// paths that projectIDHash has no entry of yet, by cursor name: an entry
// whose file is still at its path, which stands for the file and leaves
// no entry to make, or else the entry whose file is no longer at its
// path, the one further on of two. It lists every entry of every
// project, so a registration asks it once, and only when it has an
// entry to make.
func (r *Registry) movedEntries(projectIDHash string, paths []string) map[string]movedEntry {
	wanted := map[string]bool{}
	for _, path := range paths {
		if _, err := os.Lstat(r.entryPath(projectIDHash, path)); errors.Is(err, fs.ErrNotExist) && !notAtItsPath(path) {
			wanted[cursorName(path)] = true
		}
	}
	moved := map[string]movedEntry{}
	if len(wanted) == 0 {
		return moved
	}
	projects, err := r.Projects()
	if err != nil {
		return moved
	}
	for _, project := range projects {
		l, err := r.list(project)
		if err != nil {
			continue
		}
		entries := l.entries
		for _, e := range entries {
			name := cursorName(e.Path)
			if !wanted[name] || moved[name].atItsPath {
				continue
			}
			if !notAtItsPath(e.Path) {
				moved[name] = movedEntry{projectIDHash: project, path: e.Path, atItsPath: true}
				continue
			}
			if !e.readable() {
				continue
			}
			if was, ok := moved[name]; !ok || e.NextSegment > was.nextSegment {
				moved[name] = movedEntry{projectIDHash: project, path: e.Path, nextSegment: e.NextSegment}
			}
		}
	}
	return moved
}

// Holder is the project whose entry reads the session file at path, and
// the path of that entry: projectIDHash when it has an entry for path,
// or else the project whose entry of the same session file still has
// its file at its path, beside which a registration of path made no
// entry. ok is false when neither stands.
func (r *Registry) Holder(projectIDHash, path string) (holder, held string, ok bool) {
	if _, err := os.Lstat(r.entryPath(projectIDHash, path)); err == nil {
		return projectIDHash, path, true
	}
	m, found := r.movedEntries(projectIDHash, []string{path})[cursorName(path)]
	if !found || !m.atItsPath {
		return "", "", false
	}
	return m.projectIDHash, m.path, true
}

// Holders is the project whose entry reads each of paths that has
// one, by path, as Holder answers for one path. It lists every
// project's entries once, and only when projectIDHash lacks an entry
// of one of paths.
func (r *Registry) Holders(projectIDHash string, paths []string) map[string]string {
	holders := map[string]string{}
	var rest []string
	for _, path := range paths {
		if _, err := os.Lstat(r.entryPath(projectIDHash, path)); err == nil {
			holders[path] = projectIDHash
		} else {
			rest = append(rest, path)
		}
	}
	moved := r.movedEntries(projectIDHash, rest)
	for _, path := range rest {
		if m, ok := moved[cursorName(path)]; ok && m.atItsPath {
			holders[path] = m.projectIDHash
		}
	}
	return holders
}

func notAtItsPath(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}

// errMovedEntryHeld refuses to make an entry while another holds the
// entry whose cursor it would take over: made from anything else, it
// would count indexes already sent. A later registration tries again.
var errMovedEntryHeld = errors.New("follow: the entry to take over is held")

// takeOver makes the entry e, at target, from the cursor of the entry
// m names, and removes that one, under its lock. decided is false when
// that entry is no longer one to take over, and nothing is written:
// the caller makes e from what else it has. When another project's
// entry is taken over and the file at e's path cannot be observed, it
// is decided and nothing is written; a later registration tries again.
// The new entry is placed before the old one leaves, so a process that
// dies in between leaves both: the old one's reader finds its file gone
// and removes it, and the cursor it keeps is not taken up while the new
// entry stands.
func (r *Registry) takeOver(m movedEntry, projectIDHash, target string, e entryFile) (decided bool, err error) {
	beforeTakingUp(target)
	held, locked := r.lockEntry(m.projectIDHash, m.path, entryLockWait)
	if !locked {
		return true, errMovedEntryHeld
	}
	defer held.unlock()
	old, found, err := held.read()
	if err != nil || !found || !old.readable() || !notAtItsPath(old.Path) {
		return false, nil
	}
	taken := old
	taken.Path, taken.Subpath, taken.Signals = e.Path, e.Subpath, nil
	if m.projectIDHash != projectIDHash {
		var atEnd bool
		if taken, atEnd = taken.fromItsEnd(); !atEnd {
			return true, nil
		}
	}
	data, err := encode(taken)
	if err != nil {
		return true, err
	}
	if placed, err := placeNewly(target, data, true); err != nil || !placed {
		return true, err
	}
	_, err = r.leave(m.projectIDHash, []*heldEntry{held}, false)
	return true, err
}

// beforeTakingUp runs as a registration is about to take up another's
// cursor for target: before a takeover locks the entry it takes over,
// and before an entry made from a kept cursor is placed. It is a
// variable only so a test can change the registry in between, as
// another process may.
var beforeTakingUp = func(string) {}
