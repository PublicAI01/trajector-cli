package spool

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/envelope"
	"github.com/PublicAI01/trajector-cli/internal/fsatomic"
)

// recordsDirName is the subdirectory holding the second slot: every
// record that is not a rawcall. It sits beside the rawcall day
// directories, so rawcall readers must skip it by name and record
// readers start there.
const recordsDirName = "records"

// recordIndexLine is one entry in a record day's sidecar index. Every
// field is copied from the record at write time, so the index can only
// ever restate what the file says; a lost index is rebuilt by reading
// the files. Size is kept so a caller reading the index alone can
// budget a batch without a stat per file.
type recordIndexLine struct {
	RecordID   string `json:"record_id"`
	RecordKind string `json:"record_kind"`
	// Source completes the kind. A line written before it was stored
	// carries none; recordSource says how such a line is read.
	Source        string `json:"source"`
	SessionID     string `json:"session_id"`
	ProjectIDHash string `json:"project_id_hash,omitempty"`
	Size          int64  `json:"size"`
	Timestamp     string `json:"timestamp"`
}

// Record is one stored second-slot record as a reader sees it. Kind,
// SessionID, ProjectIDHash and Timestamp come from the day index; a
// record the index does not account for is attributed from its own
// bytes, and one that cannot be parsed reads back with only its id, the
// file's modification time and its raw bytes, for the caller to set
// aside. Raw is nil where the record was addressed without being read.
type Record struct {
	ID            string
	Kind          string
	SessionID     string
	ProjectIDHash string
	Timestamp     time.Time
	// Size is what the record occupies on disk. It is read from the
	// file itself, so it is the figure a caller adding up a slot gets
	// whether or not an index accounted for the record.
	Size int64
	Raw  []byte
	// source is the other half of the record's kind. It is not exported
	// because a reader addresses a record by its id and describes it by
	// its kind; which source a kind belongs to is this package's own
	// business.
	source string
}

// kind is the whole kind of a stored record. A record whose bytes name
// no kind keeps the source of the slot it sits in, because which slot
// holds a record is known even when its content is not — without one it
// could never be deleted.
func (r Record) kind() envelope.Kind {
	return envelope.Kind{Source: cmp.Or(r.source, envelope.KindSegment.Source), RecordKind: r.Kind}
}

// WriteSegment stores one segment. Storage is idempotent per record id:
// a segment already on disk is left untouched and the write reports
// success, because the id is derived from the segment's identity and
// the same segment resent after a crash must not cost a rewrite.
func (s *Spool) WriteSegment(seg envelope.Segment) error {
	data, err := seg.Bytes()
	if err != nil {
		return err
	}
	return s.writeDeclaredRecord(data, envelope.KindSegment)
}

// WriteMetaSnapshot stores one snapshot. A snapshot's id changes with
// its content, so an unchanged snapshot resent is the idempotent case
// and a changed one is simply a new record: which snapshot is current
// is the producer's knowledge, not the spool's.
func (s *Spool) WriteMetaSnapshot(snap envelope.MetaSnapshot) error {
	data, err := snap.Bytes()
	if err != nil {
		return err
	}
	return s.writeDeclaredRecord(data, envelope.KindMetaSnapshot)
}

// WriteGitSnapshot stores one git snapshot. Storage is idempotent per
// record id like a segment's: the id is derived from what the
// observation saw, so the same observation resent after a crash must
// not cost a rewrite.
func (s *Spool) WriteGitSnapshot(snap envelope.GitSnapshot) error {
	data, err := snap.Bytes()
	if err != nil {
		return err
	}
	return s.writeDeclaredRecord(data, envelope.KindGitSnapshot)
}

// WriteRecord stores one second-slot record from its own bytes, under
// the kind those bytes declare. A caller returning a record it did not
// build — a requeue — has only the bytes, and the declaration is the
// only thing that may decide where the record lands.
func (s *Spool) WriteRecord(data []byte) error {
	return s.writeDeclaredRecord(data, envelope.Kind{})
}

// writeDeclaredRecord stores one record in the records slot under the
// kind its own bytes declare. want, where it names a kind, is the kind
// the caller means to store: bytes declaring anything else are refused
// rather than stored as something the caller did not ask for.
func (s *Spool) writeDeclaredRecord(data []byte, want envelope.Kind) error {
	return s.storeRecord(recordSlot, data, want)
}

// storeRecord is the write sequence every record of every slot but the
// rawcall one goes through: the same refusals, the same day, the same
// atomic write, and the same idempotence by record id. What the slot
// changes is only what the table says about it — whether an index line
// is written beside the record, whether its bytes are charged to the
// quota, and how much of the quota it may fill.
//
// The refusals are the slot's guard and not the caller's: a record
// that names no session or no capture time can never be addressed for
// deletion afterwards, so refusing it beats storing something the user
// could not later take back.
func (s *Spool) storeRecord(sl slot, data []byte, want envelope.Kind) error {
	header, err := envelope.ReadHeader(data)
	if err != nil {
		return fmt.Errorf("spool: %w", err)
	}
	if want != (envelope.Kind{}) && header.Kind != want {
		return fmt.Errorf("spool: record %s declares %s/%s, not %s/%s", header.RecordID, header.Kind.Source, header.Kind.RecordKind, want.Source, want.RecordKind)
	}
	if header.Kind == envelope.KindRawcall {
		return fmt.Errorf("spool: record %s is a rawcall, which this slot does not hold", header.RecordID)
	}
	id, capture := header.RecordID, header.Capture
	// The spool builds a file path from the id and must not trust it.
	// Record ids and request ids share one shape rule so neither can
	// name a file outside its day directory.
	if !envelope.ValidRequestID(id) {
		return fmt.Errorf("spool: invalid record id %q", id)
	}
	// A record with no session cannot be addressed for deletion by the
	// session it came from, so it must not be stored.
	if header.SessionID == "" {
		return fmt.Errorf("spool: record %s carries no session id", id)
	}
	at, err := time.Parse(time.RFC3339Nano, capture.Timestamp)
	if err != nil || at.IsZero() {
		return fmt.Errorf("spool: record %s carries no capture timestamp", id)
	}
	var line []byte
	if sl.indexed {
		line, err = json.Marshal(recordIndexLine{
			RecordID:      id,
			RecordKind:    header.Kind.RecordKind,
			Source:        header.Kind.Source,
			SessionID:     header.SessionID,
			ProjectIDHash: capture.ProjectIDHash,
			Size:          int64(len(data)),
			Timestamp:     at.UTC().Format(time.RFC3339Nano),
		})
		if err != nil {
			return err
		}
		line = append(line, '\n')
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshLocked()

	// The same id resent later may carry a later capture timestamp and
	// so name a different day, so existence is checked across every day
	// of the slot rather than only the one this write would land in.
	if s.recordExistsLocked(sl, id) {
		return nil
	}
	if sl.counted && s.wouldExceedLocked(sl, int64(len(data))+int64(len(line))) {
		return ErrQuotaExceeded
	}

	dayDir := filepath.Join(sl.root(s.dir), at.UTC().Format(dayLayout))
	if err := s.mkdirLocked(dayDir); err != nil {
		return err
	}
	if err := fsatomic.WriteFile(filepath.Join(dayDir, id+".json"), data, 0o600); err != nil {
		return err
	}
	if sl.counted {
		s.usage += int64(len(data))
	}

	if sl.indexed {
		if err := appendLine(filepath.Join(dayDir, indexName), line); err != nil {
			return err
		}
		if sl.counted {
			s.usage += int64(len(line))
		}
	}
	s.sig = dirSignature(s.dir)
	return nil
}

func appendLine(path string, line []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(line)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func (s *Spool) recordExistsLocked(sl slot, id string) bool {
	days, err := s.slotDays(sl)
	if err != nil {
		return false
	}
	for _, dayDir := range days {
		if _, err := os.Stat(filepath.Join(dayDir, id+".json")); err == nil {
			return true
		}
	}
	return false
}

// recordFiles lists a record day's files, in record id order. The same
// filter as rawcallFiles applies: the sidecar index is skipped and so
// is anything not ending in ".json", which is what keeps a writer's
// in-flight temp out of every reader's sight.
func recordFiles(dayDir string) ([]rawcallFile, error) {
	return rawcallFiles(dayDir)
}

// readRecordIndex loads a record day's sidecar index. A missing index
// is the rebuild-from-disk case, not a failure, and an unreadable line
// costs only the metadata it carried.
func readRecordIndex(dayDir string) (map[string]recordIndexLine, error) {
	data, ok, err := openRecordFile(filepath.Join(dayDir, indexName))
	if err != nil || !ok {
		return nil, err
	}
	indexed := map[string]recordIndexLine{}
	for raw := range bytes.SplitSeq(data, []byte("\n")) {
		if len(raw) == 0 {
			continue
		}
		var line recordIndexLine
		if json.Unmarshal(raw, &line) != nil {
			continue
		}
		indexed[line.RecordID] = line
	}
	return indexed, nil
}

// recordFromIndex builds the reader's view of a file from its index
// line, or from the record's own bytes when the index missed it. read
// supplies those bytes on demand so an indexed record is never opened
// just to be described. A record read finds already gone is reported
// gone here too. A record that cannot be parsed still comes back,
// described only by its id and file time, so nothing on disk is ever
// invisible to a reader.
func recordFromIndex(f rawcallFile, indexed map[string]recordIndexLine, read func() ([]byte, bool, error)) (Record, bool, error) {
	r := Record{ID: f.id}
	if line, ok := indexed[f.id]; ok {
		r.Kind = line.RecordKind
		r.source = cmp.Or(line.Source, recordSource(line.RecordKind))
		r.SessionID = line.SessionID
		r.ProjectIDHash = line.ProjectIDHash
		if ts, err := time.Parse(time.RFC3339Nano, line.Timestamp); err == nil {
			r.Timestamp = ts
		}
	} else {
		data, present, err := read()
		if err != nil || !present {
			return Record{}, false, err
		}
		r = describeRecord(f.id, data)
	}
	if r.Timestamp.IsZero() {
		r.Timestamp = f.mod
	}
	r.Size = f.size
	return r, true, nil
}

// recordSource is the source of a record whose index line named only
// its kind. Those lines were written while each kind of this slot had
// one source, so the kind still names it; a kind no longer declared
// keeps the source of the slot the record sits in, or the record could
// never be deleted.
func recordSource(recordKind string) string {
	kinds := envelope.Kinds()
	i := slices.IndexFunc(kinds, func(k envelope.Kind) bool { return k.RecordKind == recordKind })
	if recordKind == "" || i < 0 {
		return envelope.KindSegment.Source
	}
	return kinds[i].Source
}

// describeRecord attributes a record from its bytes alone, which is the
// rebuild path. A record that does not read back as the kind it
// declares is left unattributed rather than guessed at, and so is a
// rawcall, which this slot does not hold.
func describeRecord(id string, data []byte) Record {
	r := Record{ID: id}
	header, err := envelope.ReadHeader(data)
	if err != nil || header.Kind == envelope.KindRawcall {
		return r
	}
	r.Kind, r.source = header.Kind.RecordKind, header.Kind.Source
	r.SessionID = header.SessionID
	r.ProjectIDHash = header.Capture.ProjectIDHash
	if ts, err := time.Parse(time.RFC3339Nano, header.Capture.Timestamp); err == nil {
		r.Timestamp = ts
	}
	return r
}

// EachRecord visits every stored second-slot record, oldest day first
// and by record id within a day, stopping at the first error the
// visitor returns. As with rawcalls, the files are the source of truth:
// an index entry with no file is ignored and a file the index never
// mentioned is visited anyway.
func (s *Spool) EachRecord(visit func(Record) error) error {
	return s.EachRecordWhere(func(string) bool { return true }, visit)
}

// EachRecordWhere is EachRecord restricted to the records whose id
// matches. Only a matching record's bytes are read: the id is the file
// name, so selecting on it costs a directory listing rather than a read
// of every record on the machine — the same reason DeleteWhere matches
// on the id alone.
func (s *Spool) EachRecordWhere(match func(recordID string) bool, visit func(Record) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	days, err := s.slotDays(recordSlot)
	if err != nil {
		return err
	}
	for _, dayDir := range days {
		indexed, err := readRecordIndex(dayDir)
		if err != nil {
			return err
		}
		files, err := recordFiles(dayDir)
		if err != nil {
			return err
		}
		for _, f := range files {
			if !match(f.id) {
				continue
			}
			data, present, err := openRecordFile(f.path)
			if err != nil {
				return err
			}
			if !present {
				continue
			}
			r, _, err := recordFromIndex(f, indexed, func() ([]byte, bool, error) { return data, true, nil })
			if err != nil {
				return err
			}
			r.Raw = data
			if err := visit(r); err != nil {
				return err
			}
		}
	}
	return nil
}

// OldestRecord reports when the oldest stored second-slot record was
// captured, consulting only the earliest day that holds one: its index
// leads and file modification times settle records the index missed.
func (s *Spool) OldestRecord() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	days, err := s.slotDays(recordSlot)
	if err != nil {
		return time.Time{}, false
	}
	for _, dayDir := range days {
		indexed, err := readRecordIndex(dayDir)
		if err != nil {
			return time.Time{}, false
		}
		files, err := recordFiles(dayDir)
		if err != nil {
			return time.Time{}, false
		}
		var oldest time.Time
		found := false
		for _, f := range files {
			var ts time.Time
			if line, ok := indexed[f.id]; ok {
				ts, _ = time.Parse(time.RFC3339Nano, line.Timestamp)
			}
			if ts.IsZero() {
				ts = f.mod
			}
			if !found || ts.Before(oldest) {
				oldest = ts
				found = true
			}
		}
		if found {
			return oldest, true
		}
	}
	return time.Time{}, false
}

// DeleteRecordsWhere removes every stored second-slot record the
// matcher accepts and rewrites each affected day index. The matcher
// sees the index's description of a record, never its bytes — Raw is
// nil — so an uploader deleting what it has shipped pays no reread. A
// record the index missed is described from its own bytes first, and
// one that cannot be parsed reaches the matcher with only its id and
// file time, so it can still be removed by id but never by attribution.
func (s *Spool) DeleteRecordsWhere(match func(Record) bool) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepStaleTempsLocked()
	s.rederiveLocked()
	deleted, err := s.deleteRecordsLocked(match)
	s.sig = dirSignature(s.dir)
	return deleted, err
}

// deleteRecordsLocked is the record half of every deletion. Callers
// hold s.mu and refresh the signature afterwards.
func (s *Spool) deleteRecordsLocked(match func(Record) bool) (int, error) {
	deleted := 0
	days, err := s.slotDays(recordSlot)
	if err != nil {
		return 0, err
	}
	for _, dayDir := range days {
		indexed, err := readRecordIndex(dayDir)
		if err != nil {
			return deleted, err
		}
		files, err := recordFiles(dayDir)
		if err != nil {
			return deleted, err
		}
		removed := map[string]bool{}
		for _, f := range files {
			r, present, err := recordFromIndex(f, indexed, func() ([]byte, bool, error) { return openRecordFile(f.path) })
			if err != nil {
				return deleted, err
			}
			if !present || !match(r) {
				continue
			}
			// A record another handle removed first is that handle's to
			// count, and the index line it left behind names no file, which
			// every reader here already ignores.
			if err := os.Remove(f.path); err != nil {
				if vanished(err) {
					continue
				}
				return deleted, err
			}
			s.usage -= f.size
			removed[f.id] = true
			deleted++
		}
		if len(removed) > 0 {
			err := s.rewriteIndexFileLocked(filepath.Join(dayDir, indexName), func(raw []byte) bool {
				var line recordIndexLine
				return json.Unmarshal(raw, &line) == nil && removed[line.RecordID]
			})
			if err != nil {
				return deleted, err
			}
		}
	}
	return deleted, nil
}

// DeleteSession removes everything stored for one coding session on
// both sides: second-slot records by the session id they declare,
// rawcalls by the session id their request body carries. It reports
// the two counts separately because they answer different questions —
// how much of the session's file was waiting, and how many of its API
// calls were. Deleting is addressed by id, so an empty id is refused
// rather than matched against records that carry none.
func (s *Spool) DeleteSession(sessionID string) (rawcalls, records int, err error) {
	if sessionID == "" {
		return 0, 0, errors.New("spool: no session id to delete by")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepStaleTempsLocked()
	s.rederiveLocked()
	defer func() { s.sig = dirSignature(s.dir) }()

	rawcalls, err = s.deleteRawcallsLocked(func(f rawcallFile, indexed map[string]indexLine) (bool, error) {
		key := ""
		if line, ok := indexed[f.id]; ok && line.SessionKey != "" {
			key = line.SessionKey
		} else {
			data, present, err := openRecordFile(f.path)
			if err != nil || !present {
				return false, err
			}
			// An envelope that does not parse names no session, so it
			// is kept.
			if env, err := envelope.Parse(data); err == nil {
				key = env.SessionKey()
			}
		}
		id, ok := SessionIDFromUserID(key)
		return ok && id == sessionID, nil
	})
	if err != nil {
		return rawcalls, 0, err
	}
	records, err = s.deleteRecordsLocked(func(r Record) bool { return r.SessionID == sessionID })
	if err != nil {
		return rawcalls, records, err
	}
	// Held records are the session's unuploaded data like any other,
	// so forgetting the session takes them too.
	heldGone, err := s.deleteHeldLocked(func(r Record) bool { return r.SessionID == sessionID })
	return rawcalls, records + heldGone, err
}

// SessionIDFromUserID extracts the session id Claude Code embeds in
// metadata.user_id. It is used only to address records on this device
// for deletion; it is never uploaded or compared across sources.
//
// Two spellings are recognized: a JSON object carrying a session_id
// member, and the older flat string ending in "_session_<id>". Anything
// else carries no session id this package will act on.
func SessionIDFromUserID(userID string) (string, bool) {
	if strings.HasPrefix(userID, "{") {
		var v struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal([]byte(userID), &v) != nil || v.SessionID == "" {
			return "", false
		}
		return v.SessionID, true
	}
	const marker = "_session_"
	i := strings.LastIndex(userID, marker)
	if i < 0 {
		return "", false
	}
	id := userID[i+len(marker):]
	return id, id != ""
}
