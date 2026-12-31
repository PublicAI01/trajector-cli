package follow

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/PublicAI01/trajector-cli/internal/fsatomic"
)

type movedEntry struct {
	projectIDHash string
	path          string
	nextSegment   int
	atItsPath     bool
	// follows is set while the path asked about names the same file on
	// disk as path, in the same project, and path was not asked about too.
	follows bool
}

// movedEntries are the entries, of any project, of the session files at
// paths that projectIDHash has no entry of yet, by cursor name: an entry
// whose file is still at its path, which stands for the file and leaves
// no entry to make, or else the entry whose file is no longer at its
// path, the one further on of two. An entry whose path is among paths
// too does not follow: a search that finds a file at two paths names
// neither. It lists every entry of every project, so a registration asks
// it once, and only when it has an entry to make. It lists them again
// when an entry moved meanwhile: the listing may hold that entry at
// neither path.
func (r *Registry) movedEntries(projectIDHash string, paths []string) map[string]movedEntry {
	wanted := map[string]string{}
	named := map[string]bool{}
	for _, path := range paths {
		named[path] = true
		if _, err := os.Lstat(r.entryPath(projectIDHash, path)); errors.Is(err, fs.ErrNotExist) {
			wanted[cursorName(path)] = path
		}
	}
	if len(wanted) == 0 {
		return map[string]movedEntry{}
	}
	var moved map[string]movedEntry
	for range moveTries {
		before := r.lastMove()
		moved = r.entriesOf(projectIDHash, wanted, named)
		if r.lastMove() == before {
			break
		}
	}
	return moved
}

func (r *Registry) entriesOf(projectIDHash string, wanted map[string]string, named map[string]bool) map[string]movedEntry {
	moved := map[string]movedEntry{}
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
			path, ok := wanted[name]
			if !ok || moved[name].atItsPath {
				continue
			}
			if !notAtItsPath(e.Path) {
				follows := project == projectIDHash && !named[e.Path] && sameFileOnDisk(e.Path, path)
				moved[name] = movedEntry{projectIDHash: project, path: e.Path, atItsPath: true, follows: follows}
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
	if notAtItsPath(path) {
		return "", "", false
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
		} else if !notAtItsPath(path) {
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

// notAtItsPath reports that no file is read at path. A link whose
// target is gone holds none.
func notAtItsPath(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist)
}

func sameFileOnDisk(path, other string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	otherInfo, err := os.Stat(other)
	return err == nil && os.SameFile(info, otherInfo)
}

// errMovedEntryHeld refuses to make an entry while another holds the
// entry whose cursor it would take over: made from anything else, it
// would count indexes already sent. A later registration tries again.
var errMovedEntryHeld = errors.New("follow: the entry to take over is held")

// takeOver makes the entry e, at target, from the cursor of the entry
// m names, and removes that one, under its lock. decided is false when
// that entry has left with its file, and nothing is written: the caller
// makes e from what else it has. It is decided and nothing is written,
// and a later registration tries again, when
//
//   - the entry m names was at a file still in place and is no longer one
//     to take over: another registration took it, or a later build needs it;
//   - another file than e's is at that entry's path, or the same file and
//     the entry is another project's;
//   - the entry is another project's and the file at e's path cannot be
//     observed.
//
// The new entry is placed before the old one leaves, so a process that
// dies in between leaves both and loses no cursor. The old one's reader
// removes it when its file is gone; when both paths name the file, doctor
// and the finish of an upgrade do.
func (r *Registry) takeOver(m movedEntry, projectIDHash, target string, e entryFile) (decided bool, err error) {
	beforeTakingUp(target)
	held, locked := r.lockEntry(m.projectIDHash, m.path, entryLockWait)
	if !locked {
		return true, errMovedEntryHeld
	}
	defer held.unlock()
	old, found, err := held.read()
	if err != nil || !found || !old.readable() {
		return m.atItsPath, nil
	}
	if !notAtItsPath(old.Path) && (m.projectIDHash != projectIDHash || !sameFileOnDisk(old.Path, e.Path)) {
		return true, nil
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
	r.markMove()
	_, err = r.leave(m.projectIDHash, []*heldEntry{held}, false)
	return true, err
}

const movedName = "moved"

// moveTries bounds how often movedEntries lists a registry whose entries
// keep moving.
const moveTries = 50

// markMove marks that an entry is moving to another path. It is called
// once the entry stands at both paths and before it leaves the first. A
// listing that found it at neither began before it stood at the second
// and ended after it left the first, so the mark changed meanwhile. A
// mark that cannot be written stops no takeover.
func (r *Registry) markMove() {
	_ = fsatomic.WriteFile(filepath.Join(r.dir, movedName), []byte(rand.Text()), 0o600)
}

// lastMove is the mark of the last move, empty before the first.
func (r *Registry) lastMove() string {
	mark, _ := fsatomic.ReadFile(filepath.Join(r.dir, movedName))
	return string(mark)
}

// beforeTakingUp runs as a registration is about to take up another's
// cursor for target: before a takeover locks the entry it takes over,
// and before an entry made from a kept cursor is placed. It is a
// variable only so a test can change the registry in between, as
// another process may.
var beforeTakingUp = func(string) {}

// listEntryFiles lists the directory of a project's entries. It is a
// variable only so a test can change the registry during the listing, as
// another process may.
var listEntryFiles = os.ReadDir
