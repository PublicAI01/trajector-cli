package follow

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/drift"
)

// SetEntryLockWait makes every reader in this test binary give up on
// an entry another reader holds after wait, until t ends.
func SetEntryLockWait(t testing.TB, wait time.Duration) {
	t.Helper()
	was := entryLockWait
	entryLockWait = wait
	t.Cleanup(func() { entryLockWait = was })
}

// MoveCursor writes to onto the entry registered for to.Path, from the
// cursor from, as a reader that holds the entry writes it.
func MoveCursor(r *Registry, projectIDHash string, from, to File) error {
	held, ok := r.lockEntry(projectIDHash, to.Path, entryLockWait)
	if !ok {
		return errors.New("follow: the entry could not be locked")
	}
	defer held.unlock()
	return held.advance(from, to, drift.Signals{})
}

// DieAfterMigrationStep has this process killed as soon as step of a
// migration is done, as a process killed between two steps is.
func DieAfterMigrationStep(step int) {
	afterMigrationStep = func(done int) {
		if done != step {
			return
		}
		self, err := os.FindProcess(os.Getpid())
		if err == nil {
			_ = self.Kill()
		}
		select {}
	}
}

// BeforePruneLocks has every Prune in this test binary call at with the
// path of each entry it would remove, just before it takes the entry's
// lock, until t ends.
func BeforePruneLocks(t testing.TB, at func(path string)) {
	t.Helper()
	was := beforePruneLock
	beforePruneLock = at
	t.Cleanup(func() { beforePruneLock = was })
}

// BeforeTakingUp has every registration in this test binary that takes
// up a cursor call at with the entry file it makes, until t ends.
func BeforeTakingUp(t testing.TB, at func(target string)) {
	t.Helper()
	was := beforeTakingUp
	beforeTakingUp = at
	t.Cleanup(func() { beforeTakingUp = was })
}

// BeforeCarries has every migration in this test binary call at with
// the path of each entry it is about to make, until t ends.
func BeforeCarries(t testing.TB, at func(path string)) {
	t.Helper()
	was := beforeCarry
	beforeCarry = at
	t.Cleanup(func() { beforeCarry = was })
}

// AfterMigrationSteps has every migration in this test binary call at
// with the number of each step it has done, until t ends.
func AfterMigrationSteps(t testing.TB, at func(step int)) {
	t.Helper()
	was := afterMigrationStep
	afterMigrationStep = at
	t.Cleanup(func() { afterMigrationStep = was })
}

// BeforeHandingOver has every GiveWay in this test binary call at with
// the path of each entry it is about to hand over, until t ends.
func BeforeHandingOver(t testing.TB, at func(path string)) {
	t.Helper()
	was := beforeHandingOver
	beforeHandingOver = at
	t.Cleanup(func() { beforeHandingOver = was })
}

// PlaceNew puts data at target as a new entry file is put there.
func PlaceNew(target string, data []byte) error { return placeNew(target, data, true) }

// HoldEntry holds the entry registered for path as a reader does, until
// release is called.
func HoldEntry(t testing.TB, r *Registry, projectIDHash, path string) (release func()) {
	t.Helper()
	held, ok := r.lockEntry(projectIDHash, path, entryLockWait)
	if !ok {
		t.Fatal("follow: the entry could not be locked")
	}
	return func() { held.unlock() }
}

// ListingEntryFiles has every listing of a project's entries in this
// test binary go through list, which is given the listing it stands in
// for, until t ends.
func ListingEntryFiles(t testing.TB, list func(dir string, read func(string) ([]os.DirEntry, error)) ([]os.DirEntry, error)) {
	t.Helper()
	was := listEntryFiles
	listEntryFiles = func(dir string) ([]os.DirEntry, error) { return list(dir, was) }
	t.Cleanup(func() { listEntryFiles = was })
}
