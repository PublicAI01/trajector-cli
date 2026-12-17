package upload

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/fsatomic"
	"github.com/PublicAI01/trajector-cli/internal/platform"
	"github.com/PublicAI01/trajector-cli/internal/spool"
)

// The uploader's bookkeeping files. All of them hold only ids,
// timestamps, and service settings — never record data.
// pendingUnreadableName preserves the bytes of a pending record that
// stopped parsing, set aside so uploads can continue while the
// evidence of what was discarded stays inspectable.
const (
	pendingName           = "pending.json"
	pendingUnreadableName = "pending-unreadable.json"
	stateName             = "state.json"
	handshakeName         = "handshake.json"
)

// BookkeepingFiles names every file the uploader keeps in its state
// directory, for diagnostics to copy verbatim: each holds only ids,
// timestamps, and service settings, never record data.
func BookkeepingFiles() []string {
	return []string{stateName, handshakeName, pendingName, pendingUnreadableName}
}

// pending is a batch that was offered to the service and not yet
// acknowledged. It pins the batch id to its records so a retry reuses
// the id and can never be ingested twice.
//
// Records names each record by its spool id and by the kind that says
// which slot holds it. RecordIDs and RequestIDs are the lists earlier
// builds wrote under those keys — ids alone, when a batch could carry
// rawcalls only, and when it could carry both but named no kind. They
// are read so a batch such a build left pending keeps its id through
// an upgrade, and neither is written again.
type pending struct {
	BatchID    string         `json:"batch_id"`
	Records    []pendingEntry `json:"records,omitempty"`
	RecordIDs  []string       `json:"record_ids,omitempty"`
	RequestIDs []string       `json:"request_ids,omitempty"`
}

// pendingEntry names one record of a pending batch: its spool id and
// what the record declares itself to be, spelled the way the record
// envelopes spell it. The kind is written whole, although only the
// source is matched on, because this file is copied into a diagnostic
// archive: a reader of it must be able to tell what a pending batch
// held without the spool beside it. An entry read from a file an
// earlier build wrote carries no kind at all.
type pendingEntry struct {
	ID         string `json:"id"`
	Source     string `json:"source,omitempty"`
	RecordKind string `json:"record_kind,omitempty"`
}

// holds reports whether a record still in the spool is the one this
// entry named. The source is what the match turns on, because the
// source is what names the slot: a record whose day index was lost
// still reads back with its slot's source even when its own kind
// cannot be read. An entry that names no source at all comes from a
// file an earlier build wrote and matches an id in either slot, which
// is what those builds did.
func (p pendingEntry) holds(e spool.Entry) bool {
	switch {
	case p.ID != e.ID:
		return false
	case p.Source == "":
		return true
	}
	return p.Source == e.Kind.Source
}

// Receipt is the last acknowledged upload.
type Receipt struct {
	BatchID string    `json:"batch_id"`
	Records int       `json:"records"`
	Bytes   int64     `json:"bytes"`
	At      time.Time `json:"at"`
}

// State is what the uploader remembers between flushes for surfaces
// like status to read: the last attempt, the last failure, the last
// acknowledged upload, and the last rejected batch.
type State struct {
	LastAttemptAt time.Time  `json:"last_attempt_at,omitzero"`
	LastError     string     `json:"last_error,omitempty"`
	LastErrorAt   time.Time  `json:"last_error_at,omitzero"`
	LastUpload    *Receipt   `json:"last_upload,omitempty"`
	LastRejected  *Rejection `json:"last_rejected,omitempty"`
}

// storedHandshake is the last service handshake with when it arrived,
// and beside it every "do not upload" instruction this device has been
// given that has not been answered yet — so the file explains the
// uploader's behaviour on its own, to a process that never made the
// upload and to a reader of a diagnostic archive.
//
// Persistence rule, one rule for all of them: the most recent word
// wins, and an acknowledgement is a word. Every field below arrives on
// a refusal rather than on an acknowledgement, and none of them may
// survive one — applyHandshake writes a fresh record whose refusal
// fields are all zero, which is that clearing. That covers the pause a
// 429 or a timed-out attempt left as well: a batch the service has just
// taken is newer evidence than its earlier request to wait, and holding
// uploads back on the older word would keep back exactly what the
// service has demonstrated it will accept.
type storedHandshake struct {
	platform.Handshake
	// ServiceDigest names the service whose acknowledgement this is. It
	// is a digest because the file goes into diagnostic archives.
	ServiceDigest string `json:"service_digest,omitempty"`
	// UpgradeMessage is what the service said when it last refused this
	// client's version. It sits beside the handshake rather than inside
	// it because it arrives on a 426, not on an acknowledgement.
	UpgradeMessage string `json:"upgrade_message,omitempty"`
	// AuthorizeURL and AuthorizationMessage are what the service last
	// said when it refused this account for want of a step the account
	// has to complete. They are kept apart from the version refusal
	// because both refusals can stand at the same time.
	//
	// AuthorizationRequired is stored on its own because the service may
	// supply neither the URL nor the message: without it, a refusal that
	// said nothing would read back as no refusal at all.
	AuthorizationRequired bool   `json:"authorization_required,omitempty"`
	AuthorizeURL          string `json:"authorize_url,omitempty"`
	AuthorizationMessage  string `json:"authorization_message,omitempty"`
	// CredentialRefusedSince is when the service last refused the
	// credential this device pairs with, zero when it did not. It is a
	// record and not a gate: a surface in another process must be able
	// to say why uploads stopped, but a flusher that did not meet the
	// refusal asks once for itself rather than standing on it. A new
	// pairing, an acknowledgement, or a later refusal of the endpoint or
	// of the account, which is the newer word, ends it.
	CredentialRefusedSince time.Time `json:"credential_refused_since,omitzero"`
	// AccountRefusedSince is when the service started refusing uploads
	// from this account, zero when it does not, and AccountMessage what
	// it said about the refusal. Like the refused credential it is a
	// record and not a gate: a flusher that did not meet the refusal
	// asks once for itself. A new pairing, which can be under another
	// account, ends it, and so does a later answer: an acknowledgement,
	// or another refusal of the asker, which is the newer word.
	AccountRefusedSince time.Time `json:"account_refused_since,omitzero"`
	AccountMessage      string    `json:"account_message,omitempty"`
	// NotBefore is when automatic uploads may attempt again, and
	// BackoffReason which of the waits set it. BackoffSince is when that
	// wait first started. Kept on disk rather than in the flusher's
	// memory alone so that a surface in another process can say how long
	// the wait has left, and so that a proxy restarted inside the wait
	// honours what is left of it. How far a doubling wait has escalated
	// is not kept beside it: that budgets one process's next attempt,
	// and the disk holds instructions, not budgets.
	NotBefore     time.Time `json:"not_before,omitzero"`
	BackoffReason Reason    `json:"backoff_reason,omitempty"`
	BackoffSince  time.Time `json:"backoff_since,omitzero"`
	ReceivedAt    time.Time `json:"received_at,omitzero"`
}

// LoadState reads the uploader's state; a missing or unreadable file is
// an empty state, never an error to act on.
//
// The two fields that can carry the service's own words — the last
// error's message and the last rejection's details — are cleaned again
// on the way out, the way LoadHandshake, LoadStandings and readReason
// clean theirs: this file may have been written by a build that predates
// the cleaning at the network edge, or edited by hand, and the status
// dashboard prints both.
func LoadState(dir string) State {
	var st State
	readJSON(filepath.Join(dir, stateName), &st)
	st.LastError = platform.SafeServiceText(st.LastError)
	if st.LastRejected != nil {
		st.LastRejected.Details = platform.SafeServiceText(st.LastRejected.Details)
	}
	return st
}

// LoadHandshake reads the last persisted service handshake; missing or
// unreadable means no handshake, and defaults apply. What comes back
// off disk is cleaned again: this file may have been written by a build
// that predates the cleaning, or edited by hand.
func LoadHandshake(dir string) platform.Handshake {
	var h storedHandshake
	readJSON(filepath.Join(dir, handshakeName), &h)
	return h.Handshake.Safe()
}

// PendingBatch is the batch this device offered to the service and has
// not had acknowledged: the id it is pinned to, and the spool ids it
// named. It is what a reader outside the uploader can learn about a
// batch in flight without reading the records themselves.
type PendingBatch struct {
	BatchID string
	Records []string
}

// LoadPendingBatch reports the batch left pending, if any, for a
// process that did not make the upload. A file that cannot be read as
// a pending batch reports none: only the uploader owns the recovery
// for one, and a reader must not act as though a batch stands.
//
//exportsurface:keep test support: the harness reads the pending batch with the reader that sits beside the writer
func LoadPendingBatch(dir string) (PendingBatch, bool) {
	p, ok, err := loadPending(dir)
	if err != nil || !ok {
		return PendingBatch{}, false
	}
	batch := PendingBatch{BatchID: p.BatchID, Records: make([]string, 0, len(p.Records))}
	for _, e := range p.Records {
		batch.Records = append(batch.Records, e.ID)
	}
	return batch, true
}

// LoadStandings reads every reason this device has on disk for not
// uploading, in the order the uploader itself would meet them, for
// status and doctor to report from a process that never made the upload
// itself. A pause that has elapsed by now is not a standing.
//
// All of them are returned, never just the first: more than one can
// stand at the same time — an old build whose account is also
// unauthorized — and a surface that could name only one of them would
// send the user to fix half of what is wrong. The two answers to "may
// this client upload right now" are the exception: one attempt gets one
// answer, so recording either clears the other.
//
// The service's free text is cleaned again on the way out: this file
// may have been written by a build that predates the cleaning, or
// edited by hand.
func LoadStandings(dir, version string, now time.Time) []Standing {
	var h storedHandshake
	readJSON(filepath.Join(dir, handshakeName), &h)

	var standings []Standing
	if s := versionStanding(false,
		platform.SafeServiceText(h.MinClientVersion),
		platform.SafeServiceText(h.UpgradeMessage),
		version,
	); s.Held() {
		standings = append(standings, s)
	}
	if h.AuthorizationRequired {
		standings = append(standings, Standing{
			Reason:       AuthorizationGate,
			AuthorizeURL: platform.SafeServiceURL(h.AuthorizeURL),
			Message:      platform.SafeServiceText(h.AuthorizationMessage),
		})
	}
	if !h.AccountRefusedSince.IsZero() {
		standings = append(standings, Standing{
			Reason:  AccountRefused,
			Since:   h.AccountRefusedSince,
			Message: platform.SafeServiceText(h.AccountMessage),
		})
	}
	if !h.CredentialRefusedSince.IsZero() {
		standings = append(standings, Standing{Reason: CredentialRefused, Since: h.CredentialRefusedSince})
	}
	if s, ok := h.backoff(now); ok {
		standings = append(standings, s)
	}
	return standings
}

// backoff reports the recorded pause while it still has time to run. An
// unknown reason is carried through rather than dropped: a newer build
// may name a pause this one cannot explain, and the wait itself is
// still the fact that matters.
func (h *storedHandshake) backoff(now time.Time) (Standing, bool) {
	if h.BackoffReason == Flowing || !now.Before(h.NotBefore) {
		return Standing{}, false
	}
	return Standing{Reason: h.BackoffReason, NotBefore: h.NotBefore, Since: h.BackoffSince}, true
}

// loadBackoff reads the wait the uploader is holding to. The flusher
// reads it off disk rather than out of its own memory so that a proxy
// restarted inside the wait honours what is left of it: a restart is
// routine here — idle exit, version handover, reboot — and a wait the
// next process ignores puts back exactly the load the service asked to
// shed. What is read back this way is what nothing on this machine can
// shorten: a 429, an attempt of this client's own that ran out of time
// or failed with an answer of no other class, and an endpoint refusal
// that something in front of the service may already have stopped
// making.
//
// The refusals a person answers are not read back, on purpose: a 426 is
// answered by replacing this binary, a 451 and a refused account off
// this machine entirely, and a 401 by pairing again, so a fresh process
// must be allowed to ask once rather than inherit an answer that may
// already be stale. Neither is how far a doubling wait has escalated:
// the wait itself is an instruction the next process honours, while the
// count behind it budgets the attempts of the process that was refused.
func loadBackoff(dir string, now time.Time) (Standing, bool) {
	var h storedHandshake
	readJSON(filepath.Join(dir, handshakeName), &h)
	return h.backoff(now)
}

// resolvesRefs reports whether the last acknowledgement said that the
// service puts references back, and came from this service.
func resolvesRefs(dir, service string) bool {
	var h storedHandshake
	readJSON(filepath.Join(dir, handshakeName), &h)
	return h.BlockRefs && h.ServiceDigest == serviceDigest(service)
}

func serviceDigest(service string) string {
	sum := sha256.Sum256([]byte(service))
	return hex.EncodeToString(sum[:])
}

func saveHandshake(dir string, h storedHandshake) error {
	return writeJSON(filepath.Join(dir, handshakeName), h)
}

// handshakeSource is what a handshake update arrived in. The service
// states what it does with references, and its epoch, only in an
// acknowledgement; a refusal says nothing about the service's data.
type handshakeSource int

const (
	fromAck handshakeSource = iota
	fromRefusal
)

// mergeAck overlays what an acknowledgement said onto stored.
func mergeAck(stored, ack platform.Handshake) platform.Handshake {
	return mergeHandshake(stored, ack, fromAck)
}

// mergeRefusal overlays what a refusal said onto stored.
func mergeRefusal(stored, refusal platform.Handshake) platform.Handshake {
	return mergeHandshake(stored, refusal, fromRefusal)
}

// mergeHandshake overlays update onto stored under the handshake's
// declared semantics: a zero field means the service left that setting
// alone, so the stored value survives it. The notice is the exception
// in one direction: an update that clears it removes the stored one.
// Every writer of the handshake file merges through mergeAck or
// mergeRefusal, or the file would mean different things depending on
// who wrote it last.
//
// BlockRefs and BlockRefsEpoch are never left alone by an
// acknowledgement: the latest word stands. Silence about BlockRefs means
// the service does not put references back, so a service that stops
// saying it stops receiving them; silence about BlockRefsEpoch is an
// epoch of its own, so a service that stops saying it makes the record
// of sent payloads useless rather than trusted. A refusal has no word
// about either.
func mergeHandshake(stored, update platform.Handshake, from handshakeSource) platform.Handshake {
	if from == fromAck {
		stored.BlockRefs = update.BlockRefs
		stored.BlockRefsEpoch = update.BlockRefsEpoch
	}
	if update.MinClientVersion != "" {
		stored.MinClientVersion = update.MinClientVersion
	}
	if update.FlushBytes > 0 {
		stored.FlushBytes = update.FlushBytes
	}
	if update.FlushAgeSeconds > 0 {
		stored.FlushAgeSeconds = update.FlushAgeSeconds
	}
	if update.SegmentFlushBytes > 0 {
		stored.SegmentFlushBytes = update.SegmentFlushBytes
	}
	if update.SegmentFlushAgeSeconds > 0 {
		stored.SegmentFlushAgeSeconds = update.SegmentFlushAgeSeconds
	}
	if update.SpoolQuotaBytes > 0 {
		stored.SpoolQuotaBytes = update.SpoolQuotaBytes
	}
	if update.Notice != "" || update.ClearsNotice {
		stored.Notice = update.Notice
	}
	return stored
}

// unreadablePendingError is the positive classification of pending bytes
// that are not a pending record: they parse as no JSON, or they name no
// batch id, so they can never again pin the id they exist to pin. It is
// distinct from a read failure — a file that cannot be read at all may
// still hold a valid record, so only this classification may trigger
// recovery. It carries the judged bytes so the recovery sets aside
// exactly what was judged, not whatever the file holds by then.
type unreadablePendingError struct{ raw []byte }

func (*unreadablePendingError) Error() string {
	return "the pending batch record is unreadable"
}

func loadPending(dir string) (pending, bool, error) {
	data, err := fsatomic.ReadFile(filepath.Join(dir, pendingName))
	if errors.Is(err, fs.ErrNotExist) {
		return pending{}, false, nil
	}
	if err != nil {
		return pending{}, false, err
	}
	var p pending
	if err := json.Unmarshal(data, &p); err != nil || p.BatchID == "" {
		// An unreadable pending record cannot be resent, but silently
		// dropping it would reopen the double-ingest window it exists to
		// close: the caller owns the recovery and its warning.
		return pending{}, false, &unreadablePendingError{raw: data}
	}
	for _, id := range append(p.RecordIDs, p.RequestIDs...) {
		p.Records = append(p.Records, pendingEntry{ID: id})
	}
	p.RecordIDs, p.RequestIDs = nil, nil
	return p, true, nil
}

// setAsideUnreadablePending replaces the pending file with nothing,
// preserving the unreadable bytes under pendingUnreadableName so what
// was discarded stays inspectable. A later corruption overwrites the
// same file: only the latest discard is evidence worth keeping.
func setAsideUnreadablePending(dir string, raw []byte) error {
	if err := fsatomic.WriteFile(filepath.Join(dir, pendingUnreadableName), raw, 0o600); err != nil {
		return err
	}
	return clearPending(dir)
}

func savePending(dir string, p pending) error {
	return writeJSON(filepath.Join(dir, pendingName), p)
}

func clearPending(dir string) error {
	err := os.Remove(filepath.Join(dir, pendingName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// noteAttempt records when the last upload attempt happened and how it
// went. Best-effort bookkeeping: it must never fail a flush.
func (u *Uploader) noteAttempt(uploadErr error) {
	st := LoadState(u.deps.Dir)
	now := u.deps.Now().UTC()
	st.LastAttemptAt = now
	if uploadErr != nil {
		st.LastError = uploadErr.Error()
		st.LastErrorAt = now
	} else {
		st.LastError = ""
		st.LastErrorAt = time.Time{}
	}
	u.writeState(st)
}

// noteUpload records the last acknowledged upload. Best-effort.
func (u *Uploader) noteUpload(r Receipt) {
	st := LoadState(u.deps.Dir)
	st.LastUpload = &r
	u.writeState(st)
}

// noteRejection records the last rejected batch for status and doctor
// to point at. Best-effort.
func (u *Uploader) noteRejection(rej Rejection) {
	st := LoadState(u.deps.Dir)
	st.LastRejected = &rej
	u.writeState(st)
}

// noteUpgradeRequired keeps the refused-until version and what the
// service said about it where status and doctor read the handshake,
// preserving the rest of it. Best-effort.
func (u *Uploader) noteUpgradeRequired(minVersion, message string) {
	if minVersion == "" && message == "" {
		return
	}
	u.noteRefusal(func(h *storedHandshake) {
		h.Handshake = mergeRefusal(h.Handshake, platform.Handshake{MinClientVersion: minVersion})
		h.UpgradeMessage = message
	}, "the required client version")
}

// noteAuthorizationRequired keeps the refusal and whatever the service
// said about it where status and doctor read the handshake, preserving
// the rest of it. Unlike noteUpgradeRequired it records even when both
// details are empty: the refusal itself is the part surfaces must
// report. Best-effort.
func (u *Uploader) noteAuthorizationRequired(authorizeURL, message string) {
	u.noteRefusal(func(h *storedHandshake) {
		h.clearAccountRefusal()
		h.AuthorizationRequired = true
		h.AuthorizeURL = authorizeURL
		h.AuthorizationMessage = message
	}, "the data authorization refusal")
}

// noteBackoff keeps the pause a rate limit, a timed-out attempt or a
// failed attempt just imposed, and which of them imposed it, where every
// surface reads
// what stops uploads. Best-effort, like the rest of this bookkeeping: a
// pause that cannot be written is a pause nobody takes, which costs the
// service another attempt but never costs the user a rawcall.
func (u *Uploader) noteBackoff(reason Reason, notBefore time.Time) {
	u.failedAttempts++
	u.lastFailure = reason
	u.noteRefusal(func(h *storedHandshake) {
		h.startBackoff(reason, u.deps.Now().UTC())
		h.NotBefore = notBefore
	}, "the upload pause")
}

// noteAccessRefused keeps the wait a refused endpoint imposes where
// every surface reads what stops uploads, and drops the record of a
// refused credential. How long the wait is belongs to the flusher that
// counts the refusals; this records only when it ends, because that is
// what a process which did not make the attempt has to honour.
// Best-effort, like the rest of this bookkeeping.
func (u *Uploader) noteAccessRefused(wait time.Duration) {
	now := u.deps.Now().UTC()
	u.noteRefusal(func(h *storedHandshake) {
		h.clearAccountRefusal()
		h.CredentialRefusedSince = time.Time{}
		h.startBackoff(AccessRefused, now)
		h.NotBefore = now.Add(wait)
	}, "the access refusal")
}

// noteCredentialRefused keeps a refused credential where every surface
// reads what stops uploads, and drops the wait a refused endpoint left.
// Nothing here retries the credential: only a new pairing or an
// acknowledgement ends it. An earlier refusal keeps its own start, so
// the time a surface states is how long uploads have really been
// stopped. Best-effort.
func (u *Uploader) noteCredentialRefused() {
	now := u.deps.Now().UTC()
	u.noteRefusal(func(h *storedHandshake) {
		h.clearAccountRefusal()
		h.clearAccessRefusal()
		if h.CredentialRefusedSince.IsZero() {
			h.CredentialRefusedSince = now
		}
	}, "the credential refusal")
}

// noteAccountRefused keeps the service's refusal of this account, and
// what it said about it, where every surface reads what stops uploads.
// It is the newest word about who is asking and about the account, so
// it drops what a refused credential, a refused endpoint or a step the
// account had to complete left: telling the user to complete that step
// would send them to do something that changes nothing. An earlier
// account refusal keeps its own start. Best-effort.
func (u *Uploader) noteAccountRefused(message string) {
	now := u.deps.Now().UTC()
	u.noteRefusal(func(h *storedHandshake) {
		h.AuthorizationRequired, h.AuthorizeURL, h.AuthorizationMessage = false, "", ""
		h.CredentialRefusedSince = time.Time{}
		h.clearAccessRefusal()
		if h.AccountRefusedSince.IsZero() {
			h.AccountRefusedSince = now
		}
		h.AccountMessage = message
	}, "the account refusal")
}

func (h *storedHandshake) clearAccountRefusal() {
	h.AccountRefusedSince, h.AccountMessage = time.Time{}, ""
}

func (h *storedHandshake) clearAccessRefusal() {
	if h.BackoffReason == AccessRefused {
		h.BackoffReason, h.BackoffSince, h.NotBefore = Flowing, time.Time{}, time.Time{}
	}
}

// ClearCredentialRefusal drops a refused credential from the stored
// handshake. The pairing command calls it: a credential the service
// refused says nothing about the one this device has just been given,
// and no flush is needed to establish that.
func ClearCredentialRefusal(dir string) error {
	var h storedHandshake
	readJSON(filepath.Join(dir, handshakeName), &h)
	if h.CredentialRefusedSince.IsZero() {
		return nil
	}
	h.CredentialRefusedSince = time.Time{}
	return saveHandshake(dir, h)
}

// ClearAccountRefusal drops a refused account from the stored
// handshake. A new pairing calls it: the pairing can be under another
// account, and the refusal was answered about the one before it.
func ClearAccountRefusal(dir string) error {
	var h storedHandshake
	readJSON(filepath.Join(dir, handshakeName), &h)
	if h.AccountRefusedSince.IsZero() {
		return nil
	}
	h.clearAccountRefusal()
	return saveHandshake(dir, h)
}

// startBackoff opens a pause, keeping the start of one already running
// for the same reason: a surface states how long uploads have been
// stopped, not how long ago the last attempt was refused.
func (h *storedHandshake) startBackoff(reason Reason, now time.Time) {
	if h.BackoffReason != reason || h.BackoffSince.IsZero() {
		h.BackoffSince = now
	}
	h.BackoffReason = reason
}

// noteRefusal records one kind of refusal into the stored handshake
// without disturbing the others. Several can stand at the same time —
// an old build whose account is also unauthorized — so no writer may
// build its record from scratch, or noting one would silently clear
// another and leave a surface reporting half of what is wrong. A writer
// that does mean to drop another's record clears that field itself.
func (u *Uploader) noteRefusal(apply func(*storedHandshake), what string) {
	var h storedHandshake
	readJSON(filepath.Join(u.deps.Dir, handshakeName), &h)
	apply(&h)
	h.ReceivedAt = u.deps.Now().UTC()
	if err := saveHandshake(u.deps.Dir, h); err != nil {
		u.deps.Logf("upload: persisting %s: %v", what, err)
	}
}

func (u *Uploader) writeState(st State) {
	if err := writeJSON(filepath.Join(u.deps.Dir, stateName), st); err != nil {
		u.deps.Logf("upload: persisting uploader state: %v", err)
	}
}

func readJSON(path string, into any) {
	data, err := fsatomic.ReadFile(path)
	if err != nil {
		return
	}
	// Ignore decode errors: bookkeeping files are advisory and a corrupt
	// one reads as empty.
	_ = json.Unmarshal(data, into)
}

func writeJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fsatomic.WriteFile(path, append(data, '\n'), 0o600)
}
