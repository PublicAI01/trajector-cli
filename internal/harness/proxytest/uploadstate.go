package proxytest

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/fsatomic"
	"github.com/PublicAI01/trajector-cli/internal/platform"
	"github.com/PublicAI01/trajector-cli/internal/upload"
)

// The uploader's own files, seeded here so a test can start from a
// device that has already talked to the service. upload exports every
// reader of these files but no writer, so the layout is spelled once —
// here — and every seeder reads its work back through upload's readers:
// a spelling that drifts from the uploader's fails at the seed, not in
// whatever the test went on to assert.
const handshakeFile = "handshake.json"

// Handshake is what the service tunes on this client alongside an
// acknowledged upload, in the client's own type.
type Handshake = platform.Handshake

// SeedHandshake persists what the service last said about its settings,
// as an acknowledged upload would have left it. A setting left zero
// keeps what the file already recorded, matching the merge the uploader
// applies to a handshake that speaks about one setting only.
func (s *Sandbox) SeedHandshake(h Handshake) {
	s.t.Helper()
	s.overlayHandshake(h)
	if got := upload.LoadHandshake(s.layout.UploadDir()); got == (Handshake{}) && h != (Handshake{}) {
		s.t.Fatalf("the uploader reads back no handshake after seeding %+v", h)
	}
}

// upgradeRefusal is what the file records about a version refusal: the
// minimum in the handshake's own field, the wording beside it.
type upgradeRefusal struct {
	Handshake
	UpgradeMessage string `json:"upgrade_message,omitempty"`
}

// SeedUpgradeRefusal persists the service refusing this client's
// version, as an upload that met a 426 would have left it. It does not
// disturb an authorization refusal already recorded: both refusals can
// stand at the same time.
func (s *Sandbox) SeedUpgradeRefusal(minClientVersion, message string) {
	s.t.Helper()
	s.overlayHandshake(upgradeRefusal{
		MinClientVersion: minClientVersion,
		UpgradeMessage:   message,
	})
	if got, want := upload.LoadHandshake(s.layout.UploadDir()).MinClientVersion, platform.SafeServiceText(minClientVersion); got != want {
		s.t.Fatalf("the uploader reads the seeded minimum version back as %q, want %q", got, want)
	}
	got := s.standing(upload.VersionGate, seedTime)
	if want := platform.SafeServiceText(message); got.Message != want {
		s.t.Fatalf("the uploader reads the seeded refusal wording back as %q, want %q", got.Message, want)
	}
}

// authorizationRefusal is what the file records about an authorization
// refusal. The fact is stored on its own because the service may supply
// neither detail, and a refusal that said nothing is still a refusal.
type authorizationRefusal struct {
	AuthorizationRequired bool   `json:"authorization_required"`
	AuthorizeURL          string `json:"authorize_url,omitempty"`
	AuthorizationMessage  string `json:"authorization_message,omitempty"`
}

// SeedAuthorizationRefusal persists the service refusing this account's
// uploads until its data authorization is complete, as an upload that
// met a 451 would have left it. Like SeedUpgradeRefusal it leaves the
// other refusal alone.
func (s *Sandbox) SeedAuthorizationRefusal(authorizeURL, message string) {
	s.t.Helper()
	s.overlayHandshake(authorizationRefusal{
		AuthorizationRequired: true,
		AuthorizeURL:          authorizeURL,
		AuthorizationMessage:  message,
	})
	got := s.standing(upload.AuthorizationGate, seedTime)
	if wantURL, wantMessage := platform.SafeServiceURL(authorizeURL), platform.SafeServiceText(message); got.AuthorizeURL != wantURL || got.Message != wantMessage {
		s.t.Fatalf("the uploader reads the seeded refusal back as %q / %q, want %q / %q",
			got.AuthorizeURL, got.Message, wantURL, wantMessage)
	}
}

// Reason is why the uploader is holding uploads back, in the uploader's
// own type, so a CLI-layer test names one without importing it.
type Reason = upload.Reason

const (
	RateLimited       = upload.RateLimited
	TimedOut          = upload.TimedOut
	AttemptFailed     = upload.AttemptFailed
	CredentialRefused = upload.CredentialRefused
	AccessRefused     = upload.AccessRefused
	AccountRefused    = upload.AccountRefused
)

// credentialRefusal is what the file records about a refused
// credential: when the service first refused it. Nothing here retries
// it, so the file holds no expiry for it.
type credentialRefusal struct {
	Since time.Time `json:"credential_refused_since"`
}

// SeedCredentialRefusal persists the service refusing the credential
// this device pairs with, as an upload that met a 401 would have left
// it. Like the other seeders it leaves the rest of the file alone.
func (s *Sandbox) SeedCredentialRefusal(since time.Time) {
	s.t.Helper()
	s.overlayHandshake(credentialRefusal{Since: since})
	if got := s.standing(upload.CredentialRefused, since); !got.Since.Equal(since) {
		s.t.Fatalf("the uploader reads the seeded refusal back as starting %s, want %s", got.Since, since)
	}
}

// accountRefusal is what the file records about a refused account:
// when the service first refused it, and what it last said about it.
type accountRefusal struct {
	Since   time.Time `json:"account_refused_since"`
	Message string    `json:"account_message,omitempty"`
}

// SeedAccountRefusal persists the service refusing uploads from this
// account, as an upload that met that refusal would have left it. Like
// the other seeders it leaves the rest of the file alone.
func (s *Sandbox) SeedAccountRefusal(since time.Time, message string) {
	s.t.Helper()
	s.overlayHandshake(accountRefusal{Since: since, Message: message})
	got := s.standing(upload.AccountRefused, since)
	if want := platform.SafeServiceText(message); !got.Since.Equal(since) || got.Message != want {
		s.t.Fatalf("the uploader reads the seeded refusal back as %s / %q, want %s / %q", got.Since, got.Message, since, want)
	}
}

// HeldStandings reports every reason the uploader's own files give for
// holding uploads back, read through the uploader's own reader.
func (s *Sandbox) HeldStandings(now time.Time) []upload.Standing {
	s.t.Helper()
	return upload.LoadStandings(s.layout.UploadDir(), "", now)
}

// SeedUploadPause persists the last "do not upload before" instruction
// this device was given — the service asking it to slow down, or its
// own last attempt running out of time or failing — as the flush that met one
// would have left it. Like the two refusals it leaves the rest of the
// file alone: a device can be waiting out a pause and refused at the
// same time.
func (s *Sandbox) SeedUploadPause(reason Reason, notBefore time.Time) {
	s.t.Helper()
	s.overlayHandshake(uploadPause{Reason: reason, NotBefore: notBefore})
	got := s.standing(reason, notBefore.Add(-time.Second))
	if !got.NotBefore.Equal(notBefore) {
		s.t.Fatalf("the uploader reads the seeded pause back as ending %s, want %s", got.NotBefore, notBefore)
	}
}

// uploadPause is what the file records about a pause with an expiry:
// when uploads may attempt again, and which of the three conditions asked
// for the wait.
type uploadPause struct {
	Reason    Reason    `json:"backoff_reason"`
	NotBefore time.Time `json:"not_before"`
}

// standing reads back the one standing a seeder just wrote, through the
// uploader's own reader. A seeded reason the uploader does not report
// means the spelling here has drifted from the uploader's, and the test
// fails at the seed rather than somewhere later.
func (s *Sandbox) standing(reason Reason, now time.Time) upload.Standing {
	s.t.Helper()
	// The build version is left empty on purpose: no version this
	// sandbox could claim orders against the one a test seeds, so the
	// version gate reports the requirement it was given either way.
	held := upload.LoadStandings(s.layout.UploadDir(), "", now)
	for _, standing := range held {
		if standing.Reason == reason {
			return standing
		}
	}
	s.t.Fatalf("the uploader reports no %s standing after seeding one (it reports %v)", reason, held)
	return upload.Standing{}
}

// ForgetHandshake removes everything the service has said to this
// device, leaving a machine that has never had an answer from it.
func (s *Sandbox) ForgetHandshake() {
	s.t.Helper()
	err := os.Remove(filepath.Join(s.layout.UploadDir(), handshakeFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.t.Fatal(err)
	}
}

// overlayHandshake merges update into the stored handshake the way the
// uploader merges what the service says onto what it already holds: a
// field the caller left zero is absent from the encoded update, so the
// stored value survives it. Merging through the encoded form rather
// than field by field keeps the rule stated once, in the tags of the
// types above.
func (s *Sandbox) overlayHandshake(update any) {
	s.t.Helper()
	path := filepath.Join(s.layout.UploadDir(), handshakeFile)
	stored := map[string]json.RawMessage{}
	if data, err := fsatomic.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &stored); err != nil {
			s.t.Fatal(err)
		}
	}
	maps.Copy(stored, s.statedFields(update))
	data, err := json.Marshal(stored)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.t.Fatal(err)
	}
	if err := fsatomic.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

// statedFields is v as the fields it actually states.
func (s *Sandbox) statedFields(v any) map[string]json.RawMessage {
	s.t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		s.t.Fatal(err)
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &fields); err != nil {
		s.t.Fatal(err)
	}
	return fields
}

// Rejection is why a batch was set aside, in the uploader's own type.
type Rejection = upload.Rejection

// Cause is which side set a batch aside, with its values re-exported
// so CLI-layer tests name a scenario without importing the domain
// package.
type Cause = upload.Cause

const (
	CauseRefused    = upload.CauseRefused
	CauseUnreadable = upload.CauseUnreadable
	CauseTooLarge   = upload.CauseTooLarge
)

// RejectedBatch is one quarantined batch as the rejected store holds it.
type RejectedBatch = upload.RejectedBatch

// pendingFile names the batch an upload is waiting on, beside the
// uploader's other bookkeeping.
const pendingFile = "pending.json"

// PendingBatch is the batch in flight, in upload's own type.
type PendingBatch = upload.PendingBatch

// SeedPendingBatch pins a batch id to the records it was offered with,
// the way an upload waiting for its acknowledgement left it. The
// records keep waiting in the spool: a pending batch is what the
// uploader remembers about them, not a place they moved to.
func (s *Sandbox) SeedPendingBatch(batchID string, recordIDs ...string) {
	s.t.Helper()
	type entry struct {
		ID string `json:"id"`
	}
	records := make([]entry, 0, len(recordIDs))
	for _, id := range recordIDs {
		records = append(records, entry{ID: id})
	}
	data, err := json.Marshal(struct {
		BatchID string  `json:"batch_id"`
		Records []entry `json:"records"`
	}{BatchID: batchID, Records: records})
	if err != nil {
		s.t.Fatal(err)
	}
	if err := os.MkdirAll(s.layout.UploadDir(), 0o700); err != nil {
		s.t.Fatal(err)
	}
	if err := fsatomic.WriteFile(filepath.Join(s.layout.UploadDir(), pendingFile), append(data, '\n'), 0o600); err != nil {
		s.t.Fatal(err)
	}
	if got, ok := s.PendingBatch(); !ok || got.BatchID != batchID || len(got.Records) != len(recordIDs) {
		s.t.Fatalf("the uploader reads back %+v (present: %t) after seeding batch %s with %d record(s)", got, ok, batchID, len(recordIDs))
	}
}

// PendingBatch reports the batch this device is waiting on an
// acknowledgement for, read the way the uploader itself reads it.
func (s *Sandbox) PendingBatch() (PendingBatch, bool) {
	s.t.Helper()
	return upload.LoadPendingBatch(s.layout.UploadDir())
}

// reasonFile names the recorded reason inside a quarantined batch.
const reasonFile = "reason.json"

// QuarantineBatch sets records aside under one batch id, the way a
// service rejection would have left them. The records are the bytes as
// they were spooled, keyed by request id — a test that wants one to be
// unreadable passes bytes that are not a rawcall. An empty At gets a
// fixed timestamp and an unstated record count is the number of records
// passed: most tests do not care about either.
func (s *Sandbox) QuarantineBatch(rej Rejection, records map[string][]byte) {
	s.t.Helper()
	if rej.At.IsZero() {
		rej.At = seedTime
	}
	if rej.Records == 0 {
		rej.Records = len(records)
	}
	dir := filepath.Join(s.layout.RejectedDir(), rej.BatchID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.t.Fatal(err)
	}
	for requestID, data := range records {
		if err := fsatomic.WriteFile(filepath.Join(dir, requestID+".json"), data, 0o600); err != nil {
			s.t.Fatal(err)
		}
	}
	reason, err := json.Marshal(rej)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := fsatomic.WriteFile(filepath.Join(dir, reasonFile), append(reason, '\n'), 0o600); err != nil {
		s.t.Fatal(err)
	}
	for _, b := range s.QuarantinedBatches() {
		if b.BatchID == rej.BatchID && b.Records == len(records) {
			return
		}
	}
	s.t.Fatalf("the uploader does not read batch %s back with %d record(s)", rej.BatchID, len(records))
}

// QuarantinedBatches reports every batch waiting in the rejected store,
// read the way the surfaces that warn about them read it.
func (s *Sandbox) QuarantinedBatches() []RejectedBatch {
	s.t.Helper()
	batches, err := upload.ListRejected(s.layout.RejectedDir())
	if err != nil {
		s.t.Fatal(err)
	}
	return batches
}

// QuarantinedRecords counts the rawcalls waiting across every
// quarantined batch.
func (s *Sandbox) QuarantinedRecords() int {
	s.t.Helper()
	records := 0
	for _, b := range s.QuarantinedBatches() {
		records += b.Records
	}
	return records
}

// QuarantinedRecordIDs lists the ids of the records one quarantined
// batch still holds, in order and with the reason file left out, for a
// test that must see which records a deletion kept rather than only how
// many.
func (s *Sandbox) QuarantinedRecordIDs(batchID string) []string {
	s.t.Helper()
	files, err := os.ReadDir(filepath.Join(s.layout.RejectedDir(), batchID))
	if err != nil {
		return nil
	}
	var ids []string
	for _, f := range files {
		name := f.Name()
		if f.IsDir() || name == reasonFile || filepath.Ext(name) != ".json" {
			continue
		}
		ids = append(ids, strings.TrimSuffix(name, ".json"))
	}
	sort.Strings(ids)
	return ids
}
