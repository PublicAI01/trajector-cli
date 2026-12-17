package upload

import (
	"fmt"

	"github.com/PublicAI01/trajector-cli/internal/spool"
)

// A lease is one batch id pinned to the records it was offered with,
// alive from before the batch's first attempt until the one transition
// that ends it. The uploader's two invariants are enforced here and
// argued nowhere else:
//
//   - An acknowledgement is the only trigger that deletes records:
//     settle is the single transition that removes spool records without
//     preserving them elsewhere. quarantine moves records aside whole,
//     and release only drops the pin once nothing is left behind it.
//
//   - A batch id is never reused for different content: the id and its
//     record set are persisted as one pair before the first attempt
//     (pin), a retry resumes that pair (resumeLease), and every ending
//     transition clears the pair as one — no path hands an offered id to
//     new records, so the service can treat a repeated id as a
//     repeated batch.
type lease struct {
	dir string
	p   pending
	// resumed says an earlier attempt already offered this id. The
	// service may have stored that attempt and lost only its
	// acknowledgement, so an acknowledgement of this one does not say
	// which attempt the service keeps.
	resumed bool
}

// newLease mints the id of a batch about to be built. Nothing is on disk
// yet: which records the batch holds is known only once it is built, and
// pin must follow before the batch is offered.
func newLease(dir string) (lease, error) {
	id, err := newBatchID()
	if err != nil {
		return lease{}, err
	}
	return lease{dir: dir, p: pending{BatchID: id}}, nil
}

// pin persists the id with the records the batch holds, before anything
// is sent. Without the persisted lease a lost acknowledgement could be
// re-uploaded under a fresh id and ingested twice; better not to start.
func (l lease) pin(entries spool.Entries) error {
	// The pending record names each record with the slot that holds it,
	// so what the lease pinned stays one record and never an id two
	// slots could both answer to.
	records := make([]pendingEntry, 0, len(entries))
	for _, e := range entries {
		records = append(records, pendingEntry{ID: e.ID, Source: e.Kind.Source, RecordKind: e.Kind.RecordKind})
	}
	if err := savePending(l.dir, pending{BatchID: l.p.BatchID, Records: records}); err != nil {
		return fmt.Errorf("recording the batch before sending it: %w", err)
	}
	return nil
}

// resumeLease reloads the persisted lease, if any, so a retry offers
// the same id for the same records.
func resumeLease(dir string) (lease, bool, error) {
	p, ok, err := loadPending(dir)
	return lease{dir: dir, p: p, resumed: true}, ok, err
}

func (l lease) id() string { return l.p.BatchID }

// ids is the set of spool ids this lease named. It is the half of
// wants that a stored record can be matched on without reading it, so a
// reader can narrow to this lease's records before paying for their
// bytes; an id spelled the same in both slots passes here and is
// settled by wants.
func (l lease) ids() map[string]bool {
	ids := make(map[string]bool, len(l.p.Records))
	for _, p := range l.p.Records {
		ids[p.ID] = true
	}
	return ids
}

// wants reports whether a record still in the spool is one this lease
// named.
func (l lease) wants(e spool.Entry) bool {
	for _, p := range l.p.Records {
		if p.holds(e) {
			return true
		}
	}
	return false
}

// settle ends the lease on the service's acknowledgement — the only
// transition that deletes records.
func (l lease) settle(sp *spool.Spool, acked spool.Entries) error {
	if err := sp.DeleteEntries(acked); err != nil {
		// The batch is acknowledged but its records are still on disk.
		// The lease must survive so the next flush retries under the same
		// id and the service ignores the duplicate.
		return fmt.Errorf("deleting acknowledged records: %w", err)
	}
	if err := l.clear(); err != nil {
		return fmt.Errorf("releasing the pending batch: %w", err)
	}
	return nil
}

// release ends a lease whose id no longer protects anything: every
// record behind it is already gone from the spool — withdrawn, or set
// aside whole — so no later flush could re-upload them under a fresh
// id.
func (l lease) release() error { return l.clear() }

// quarantine ends the lease by moving its records into the rejected
// store. moved reports whether they actually left the spool: false
// means nothing moved and the lease stands, so the next flush meets the
// same refusal under the same id; true with an error means the records
// are quarantined but the id is still pinned.
func (l lease) quarantine(rejectedDir string, sp *spool.Spool, rej Rejection, entries spool.Entries) (moved bool, err error) {
	if err := quarantine(rejectedDir, sp, rej, entries); err != nil {
		return false, err
	}
	return true, l.clear()
}

// clear drops the persisted pair. Every ending transition funnels
// through here, so the lease file cannot outlive its lease or vanish
// while one stands.
func (l lease) clear() error { return clearPending(l.dir) }
