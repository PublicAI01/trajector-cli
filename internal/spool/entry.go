package spool

import (
	"time"

	"github.com/PublicAI01/trajector-cli/internal/envelope"
)

// Entry is one stored record as a caller that takes records out of the
// spool sees it: what the record declares itself to be, the id it is
// addressed by, and its bytes. Records of every kind read back as an
// Entry, so such a caller iterates, counts and deletes records once
// rather than once per kind.
//
// Kind names the slot as well as the record. The source decides which
// directory holds the record, so an entry addresses itself: an id that
// happens to be spelled the same in each of them still names one
// entry. A record whose bytes name no kind keeps the
// source of the slot it sits in, or it could never be deleted.
type Entry struct {
	Kind envelope.Kind
	ID   string
	// SessionKey groups the rawcalls of one coding session. It comes
	// from the day index, and is empty both for a rawcall the index
	// missed and for every record of the second slot, which carries its
	// session inside its own bytes.
	SessionKey string
	Timestamp  time.Time
	// Raw is the record's bytes, nil for an entry that List named and
	// Load did not read.
	Raw  []byte
	path string
}

// Entries is a set of stored records, of any kind and from either
// slot.
type Entries []Entry

// inRawcallSlot reports whether an entry's kind puts it in the rawcall
// slot rather than the records slot. It is the only mapping from a
// record's kind to its slot, and it reaches no further: no kind names
// the held slot, because what puts a record there is a scan of the
// record's own lines and not anything the record declares about
// itself.
func (e Entry) inRawcallSlot() bool { return e.Kind.Source == envelope.KindRawcall.Source }

// List names every stored record of every kind: the rawcalls, oldest day
// first, then the second slot. No record is read, so a caller chooses
// what to send, and in what order, before it pays for any bytes. A
// second-slot record the index does not name is listed under the source
// of its slot alone; Load reads its kind.
func (s *Spool) List() (Entries, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out Entries
	err := s.eachStored(rawcallSlot, func(dayDir string, files []rawcallFile) error {
		indexed, err := readIndex(dayDir)
		if err != nil {
			return err
		}
		for _, f := range files {
			key, at := f.describe(indexed)
			out = append(out, Entry{Kind: envelope.KindRawcall, ID: f.id, SessionKey: key, Timestamp: at, path: f.path})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.eachStored(recordSlot, func(dayDir string, files []rawcallFile) error {
		indexed, err := readRecordIndex(dayDir)
		if err != nil {
			return err
		}
		for _, f := range files {
			r := Record{ID: f.id, Timestamp: f.mod}
			if _, ok := indexed[f.id]; ok {
				if r, _, err = recordFromIndex(f, indexed, nil); err != nil {
					return err
				}
			}
			out = append(out, Entry{Kind: r.kind(), ID: r.ID, Timestamp: r.Timestamp, path: f.path})
		}
		return nil
	})
	return out, err
}

// Load reads the bytes of an entry that List named. It reports false
// for a record deleted since.
func (e Entry) Load() (Entry, bool, error) {
	data, present, err := openRecordFile(e.path)
	if err != nil || !present {
		return Entry{}, false, err
	}
	e.Raw = data
	if !e.inRawcallSlot() && e.Kind.RecordKind == "" {
		e.Kind = describeRecord(e.ID, data).kind()
	}
	return e, true, nil
}

// eachStored visits the days of one slot, oldest first, with the record
// files each holds.
func (s *Spool) eachStored(sl slot, visit func(dayDir string, files []rawcallFile) error) error {
	days, err := s.slotDays(sl)
	if err != nil {
		return err
	}
	for _, dayDir := range days {
		files, err := rawcallFiles(dayDir)
		if err != nil {
			return err
		}
		if err := visit(dayDir, files); err != nil {
			return err
		}
	}
	return nil
}

// DeleteEntries removes the named records, each from the slot its own
// kind names. An id spelled the same in each of them is deleted only
// from the slot the entry named, so deleting one record never takes
// another record with it.
func (s *Spool) DeleteEntries(entries Entries) error {
	rawcalls, records := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		if e.inRawcallSlot() {
			rawcalls[e.ID] = true
			continue
		}
		records[e.ID] = true
	}
	if len(rawcalls) > 0 {
		if _, err := s.DeleteWhere(func(id string) bool { return rawcalls[id] }); err != nil {
			return err
		}
	}
	if len(records) > 0 {
		if _, err := s.DeleteRecordsWhere(func(r Record) bool { return records[r.ID] }); err != nil {
			return err
		}
	}
	return nil
}

// OldestEntry reports when the oldest record still waiting in the
// spool was captured, of whichever kind that is, and false when the
// spool holds none.
func (s *Spool) OldestEntry() (time.Time, bool) {
	oldest, found := s.Oldest()
	if at, ok := s.OldestRecord(); ok && (!found || at.Before(oldest)) {
		oldest, found = at, true
	}
	return oldest, found
}
