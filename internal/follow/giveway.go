package follow

import (
	"cmp"
	"errors"
	"slices"
)

// GiveWay removes each entry of projectIDHash whose path has an entry
// in one of nearer as well, and reports how many it removed. nearer are
// the projects whose roots lie below projectIDHash's root: a session
// file registered in both belongs to the nearer one. The entry that
// stays goes on from the cursor of the two that has read further, past
// every segment index either has given out (goingOn). Each entry
// counted segment indexes from 0, and the service keeps the first
// segment it is given under an index, so going on from a smaller index
// would send new lines under indexes the service already holds.
//
// Both entries are locked before either is read, and a pair of which a
// reader holds either is left to the next call. An entry this build
// cannot read, on either side, is left as it is. GiveWay is for a
// process that is in no hurry, as Prune is.
func (r *Registry) GiveWay(projectIDHash string, nearer []string) (removed int, err error) {
	if len(nearer) == 0 {
		return 0, nil
	}
	l, err := r.list(projectIDHash)
	if err != nil {
		return 0, err
	}
	entries := l.entries
	left := map[string]string{}
	var errs []error
	for _, e := range entries {
		if !e.readable() {
			continue
		}
		for _, to := range nearer {
			beforeHandingOver(e.Path)
			done, err := r.handOver(projectIDHash, e.Path, to, e.Path)
			errs = append(errs, err)
			if done {
				removed++
				left[SessionOf(e.Path)] = e.Path
				break
			}
		}
	}
	errs = append(errs, r.dropMarksOfLeft(projectIDHash, left))
	return removed, errors.Join(errs...)
}

// beforeHandingOver runs as GiveWay is about to hand over the entry of
// path. It is a variable only so a test can look at the registry
// between two entries.
var beforeHandingOver = func(string) {}

// handOver gives the entry of toPath in to the cursor of projectIDHash's
// entry of path, when that one has read further, together with what
// reading that entry noticed, and removes projectIDHash's entry while it
// still holds both locks. Nothing else is written between the two: two
// entries that go on from one cursor are left only by a process killed
// between that write and that removal, or by a removal that fails.
// done is false, and nothing is written, when to has no entry of toPath,
// the two paths no longer name one file, or either entry is held by another or is one this build cannot read.
func (r *Registry) handOver(projectIDHash, path, to, toPath string) (done bool, err error) {
	if r.registered(to, toPath) != nil {
		return false, nil
	}
	from, locked := r.lockEntry(projectIDHash, path, 0)
	if !locked {
		return false, nil
	}
	defer from.unlock()
	stays, locked := r.lockEntry(to, toPath, 0)
	if !locked {
		return false, nil
	}
	defer stays.unlock()
	e, found, err := from.read()
	kept, keptFound, keptErr := stays.read()
	if err != nil || keptErr != nil || !found || !keptFound || !e.readable() || !kept.readable() || path != toPath && !sameFileOnDisk(path, toPath) {
		return false, nil
	}
	further, other := kept, e
	if e.NextSegment > kept.NextSegment || (e.NextSegment == kept.NextSegment && e.Offset > kept.Offset) {
		further, other = e, kept
	}
	cursor, bound := goingOn(further, other)
	err = stays.write(func(f *entryFile) error {
		f.File = f.advancedTo(cursor)
		f.Bound = bound
		if e.Signals != nil {
			f.Signals = plus(f.Signals, *e.Signals)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if err := r.dropEntry(projectIDHash, path); err != nil {
		return false, err
	}
	return true, nil
}

// goingOn is the cursor the entry that stays goes on from, and its
// bound: the cursor of further, the entry that has read further, with
// a next segment index past every index either entry may have given
// out. A bound of further's that stands past every index of other's is
// kept, and its read is taken again under its own index. Any other
// bound is dropped, and further's cursor, which that read did not move,
// is read again under the next index: no index is given out twice, and
// nothing past the cursor is passed unsent.
func goingOn(further, other entryFile) (File, *segmentBound) {
	if b, ok := further.standingBound(); ok && b.Segment >= other.nextUnused() {
		return further.File, &b
	}
	cursor := further.File
	cursor.NextSegment = max(further.nextUnused(), other.nextUnused())
	return cursor, nil
}

// LeaveOneOfEach removes, of the entries of projectIDHash whose paths
// name one file on disk and one session file, all but one, and reports
// how many it removed. The one that stays goes on from the further
// cursor, as in GiveWay. Which one stays is decided for the session and
// not for the file, so the entries of its main file and of its agent
// files end up under one path: the path more of them are at, or else the
// one more indexes were given out from. Two copies
// of a session file are left as they are: each may hold lines the other
// lacks. A pair of which a reader holds either is left to the next call.
func (r *Registry) LeaveOneOfEach(projectIDHash string) (removed int, err error) {
	l, err := r.list(projectIDHash)
	if err != nil {
		return 0, err
	}
	entries := slices.DeleteFunc(l.entries, func(e entryFile) bool { return !e.readable() })
	at, given := map[string]int{}, map[string]int{}
	for _, e := range entries {
		at[SessionOf(e.Path)]++
		given[SessionOf(e.Path)] += e.nextUnused()
	}
	slices.SortStableFunc(entries, func(a, b entryFile) int {
		one, other := SessionOf(a.Path), SessionOf(b.Path)
		return cmp.Or(cmp.Compare(at[other], at[one]), cmp.Compare(given[other], given[one]), cmp.Compare(one, other))
	})
	stay := map[string][]string{}
	left := map[string]string{}
	var errs []error
	for _, e := range entries {
		name := cursorName(e.Path)
		i := slices.IndexFunc(stay[name], func(path string) bool { return sameFileOnDisk(path, e.Path) })
		if i < 0 {
			stay[name] = append(stay[name], e.Path)
			continue
		}
		done, err := r.handOver(projectIDHash, e.Path, projectIDHash, stay[name][i])
		errs = append(errs, err)
		if done {
			removed++
			left[SessionOf(e.Path)] = e.Path
		}
	}
	errs = append(errs, r.dropMarksOfLeft(projectIDHash, left))
	return removed, errors.Join(errs...)
}
