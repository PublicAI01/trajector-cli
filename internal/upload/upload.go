// Package upload drains the spool into acknowledged batches. A flush
// triggers when the spool crosses a size or age threshold (the service
// can tune both through the handshake it returns with every
// acknowledgement) and then drains the spool completely, one bounded
// batch at a time. Records are deleted only after the service
// acknowledges the batch that carried them, and a batch id is assigned
// before its first attempt and persisted until acknowledgement, so a
// retried upload can never be ingested twice.
package upload

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/batch"
	"github.com/PublicAI01/trajector-cli/internal/envelope"
	"github.com/PublicAI01/trajector-cli/internal/mediablock"
	"github.com/PublicAI01/trajector-cli/internal/platform"
	"github.com/PublicAI01/trajector-cli/internal/redact"
	"github.com/PublicAI01/trajector-cli/internal/spool"
)

// Default flush thresholds, used until a handshake overrides them.
const (
	defaultFlushBytes int64 = 10 << 20
	defaultFlushAge         = 24 * time.Hour
	// maxAloneBytes keeps a batch that has to carry every image itself
	// small enough for one request, with room for the record that passes
	// the limit.
	maxAloneBytes int64 = 30 << 20
	// maxBatchBytes is the most one batch may come to before compression.
	// A larger one is set aside on this machine instead of sent.
	maxBatchBytes int64 = 96 << 20
	// The records read from session files leave on thresholds of their
	// own, far below the ones for recorded calls: they describe a
	// session still running, so they leave while it runs.
	defaultSegmentFlushBytes int64 = 1 << 20
	defaultSegmentFlushAge         = 5 * time.Minute
)

// Disposition is what this client does with one batch once the service
// has answered for it. The five values are the whole of the answer set
// the upload contract defines, and the service side names the same
// five, so an answer that maps to none of them is a contract this
// client does not implement rather than a batch it mishandled.
//
// A disposition is about one batch. What a whole flush amounts to is an
// Outcome, derived from the disposition of the batch the flush stopped
// at plus facts only the flush knows — how many batches it acknowledged,
// whether the spool was empty, whether it stayed under the thresholds.
type Disposition string

const (
	// Ack: the service acknowledged the batch, so its records are
	// deleted. The only value that deletes anything.
	Ack Disposition = "ack"
	// RetrySameID: keep the data and offer it again under the same batch
	// id. Nothing is deleted and nothing is quarantined, so a service
	// that already stored the batch recognizes the id and does not store
	// it twice.
	RetrySameID Disposition = "retry_same_id"
	// PauseUploads: the service refuses this client version. Everything
	// is kept, nothing is quarantined, and automatic flushes stop until
	// an upload is acknowledged.
	PauseUploads Disposition = "pause_uploads"
	// PauseUploadsAuthorize: what PauseUploads does, with the user told
	// to complete a step on the web instead of to upgrade. It is
	// a value of its own because what the user reads is the whole of
	// what this answer exists to get right.
	PauseUploadsAuthorize Disposition = "pause_uploads_authorize"
	// Quarantine: the service will never take this batch. Its records
	// move to the local quarantine — never deleted — so the uploads
	// behind them flow again.
	Quarantine Disposition = "quarantine"
)

// Outcome names the terminal states of one Flush call: what the
// disposition of the batch the flush stopped at means for the flush as
// a whole, or, when no batch was offered, what stopped it from
// offering one.
type Outcome string

const (
	// Uploaded means at least one batch was acknowledged.
	Uploaded Outcome = "uploaded"
	// Empty means the spool held nothing.
	Empty Outcome = "empty"
	// BelowThreshold means an unforced flush found the spool under both
	// thresholds.
	BelowThreshold Outcome = "below_threshold"
	// Paused means uploads are held back by a refusal about who is
	// asking: no device token is stored, the service will not take the
	// one this device holds, it does not take uploads from this account,
	// or it refuses this client the endpoint outright. Capture continues
	// and the data is untouched; the standing beside this outcome names
	// which of these it is, and a forced flush may still try.
	Paused Outcome = "paused"
	// UpgradeRequired means the service refused this client version;
	// automatic flushes stop for this process. Data is untouched, and a
	// forced flush may still try.
	UpgradeRequired Outcome = "upgrade_required"
	// AuthorizationRequired means the service will not take uploads from
	// this account until the user completes a step on the web — the data
	// authorization, or another step the service's message names;
	// automatic flushes stop for this process. Data is untouched, and a
	// forced flush may still try — which is the recovery path, since the
	// user completes the step elsewhere and nothing local has to change
	// for uploads to resume.
	AuthorizationRequired Outcome = "authorization_required"
	// Deferred means automatic uploads are holding off until a pause
	// elapses: one the service asked for, or the backoff after an
	// attempt that ran out of time. A forced flush ignores it.
	Deferred Outcome = "deferred"
	// Rejected means the service refused a batch permanently and its
	// records were quarantined; the flush stopped there.
	Rejected Outcome = "rejected"
)

// Result reports what one Flush call did. Batches and Records count
// acknowledged uploads, so a failed flush can still report the progress
// it made before failing. Outcome is the authoritative signal; an error
// returned alongside it is detail, never a replacement for it.
type Result struct {
	Outcome Outcome
	// Disposition is what this flush did with the last batch it offered,
	// empty when it offered none. Outcome is derived from it, so a
	// caller wanting the flush's answer reads Outcome; a caller checking
	// this client against the upload contract reads this.
	Disposition Disposition
	Batches     int
	Records     int
	// Standing is the one reason this flush stopped, zero when nothing
	// stopped it. It carries its own explanation and remedy, so a caller
	// never reads the handshake file across processes to word them, and
	// never derives from a version number or a URL what the standing
	// already states. A flush reports the standing that stopped it; a
	// diagnosis reports every standing held, because more than one can
	// be.
	Standing Standing
	// SetAside lists the rejections this flush itself wrote for records
	// that no longer read back as what they claim to be, or that could
	// not be masked. They were never sent; they stop blocking the uploads
	// behind them, and status and doctor keep pointing at them. Each
	// entry carries its Cause, so a renderer says why without re-deriving
	// it.
	SetAside []Rejection
}

// Deps is everything the uploader needs from the world outside it.
type Deps struct {
	Spool *spool.Spool
	// Service posts batches and returns acknowledgements.
	Service *platform.Client
	// DeviceToken reads the device pairing token; empty with no error
	// means the device is signed out and uploads pause.
	DeviceToken func() (string, error)
	// Withdrawn reports whether a project's consent has since been
	// withdrawn, by project id hash. It must answer false when it cannot
	// tell: see dropWithdrawn. Nil means nothing is withdrawn.
	Withdrawn func(projectIDHash string) bool
	Version   string
	// Dir holds the uploader's bookkeeping files.
	Dir string
	// RejectedDir is where the records of a service-rejected batch are
	// moved so they stop blocking the uploads behind them.
	RejectedDir string
	// Run supplies the capture runtime metadata each batch carries. Nil
	// means batches carry zero counters.
	Run  func() batch.Run
	Logf func(format string, args ...any)
	// Now supplies timestamps; nil means time.Now.
	Now func() time.Time
	// OnUnmaskableRecord is called, once per flush, when a record was
	// set aside because this build could not mask it — not because its
	// bytes were unreadable. Nil means nothing more than the set-aside
	// happens. The uploader has no say over recording; the caller that
	// does is told, and decides.
	OnUnmaskableRecord func()
	// OmitImagesAndDocuments reports whether the user turned image and
	// document upload off. It is asked once per batch, so a change
	// reaches the next batch built, including records captured before
	// it. Nil means they are uploaded.
	OmitImagesAndDocuments func() bool
}

// Uploader drains the spool into batches. One Uploader serializes its
// flushes; the proxy process holds the only instance, so there is one
// flusher per machine.
type Uploader struct {
	deps Deps
	mu   sync.Mutex

	// closing is set the moment Close is asked, before Close holds the
	// lock, and is never cleared. A flush running under the lock reads
	// it between batches and ends there, so the wait Close has for the
	// lock is bounded by one attempt and not by the backlog; a flush
	// asked after it is refused. abandon is closed when that one attempt
	// outlasts Close's budget too: every attempt derives its context
	// from it, so the one in flight stops and a later one never starts.
	// closed records that Close ran its final flush, so a second Close
	// does nothing.
	closing         atomic.Bool
	abandon         chan struct{}
	abandonAttempts func()
	closed          bool

	// The gates suppress automatic flushes only; a forced flush
	// walks straight past them. They reset on any acknowledged upload,
	// and none of them is inherited: every one is answered by a person or
	// by another machine, never by time, so a fresh process gets to find
	// out for itself instead of standing on a refusal that may already be
	// over. A refusal a flusher met is still written down, so a surface
	// in another process can say why uploads stopped — but what that
	// process reads back is a record to report, never a gate it takes
	// over. The wait a 429, a timeout or a refused endpoint leaves is
	// read back — see loadBackoff for why those are different.
	//
	// authorizationGate is a gate of its own rather than a second meaning
	// for upgradeGate: an old build whose account is also unauthorized
	// holds both conditions at once, and sharing one carrier would let
	// status and doctor name only one of them — which is the whole of
	// what this gate buys the user.
	//
	// credentialGate carries the refusal of the credential this device
	// pairs with. A refused endpoint is not a gate at all — nothing on
	// this machine answers it — so it takes a widening wait instead.
	//
	// accountGate carries the service's refusal of uploads from this
	// account. It is a gate and not a wait because the answer names the
	// account: asking again on a timer only repeats a question the
	// service has answered.
	//
	// refusedToken is the token the credential or the account refusal
	// was answered about, so either gate opens for a different one:
	// pairing again is the remedy for a refused credential, a new
	// pairing can be under another account, and asking with a new
	// credential is a new question.
	upgradeGate       Standing
	authorizationGate Standing
	accountGate       Standing
	credentialGate    Standing
	refusedToken      string
	// timeouts counts consecutive timed-out upload attempts, refusals
	// consecutive refused-endpoint answers, and failures consecutive
	// attempts that failed with an answer of no other class — a 5xx, a
	// connection refused or reset, a name that did not resolve, an error
	// on this machine before the request was sent, a 2xx that did not
	// echo the batch id. Each one lengthens the wait before the next
	// automatic attempt, and a timeout also widens that attempt's
	// budget, so the batch at the head of the queue is never retried
	// forever on the terms that just failed. All three count this
	// process's own attempts and none goes to disk: a process that did
	// not make the failed attempt starts its own count. Any acknowledged
	// upload resets them.
	timeouts int
	refusals int
	failures int

	// failedAttempts counts every attempt since the last acknowledged
	// upload that the service answered with a transient failure or
	// that never reached it, whichever class the backoff gave it, and
	// lastFailure is the class of the latest. They ride in the next
	// batch's run metadata, so a reader of batches sees what the
	// uploads between two acknowledgements met. Like the three above
	// they are this process's own and an acknowledgement resets them.
	failedAttempts int
	lastFailure    Reason

	// sent is what sent-blocks.json holds, read on first use. This
	// process is the only one that adds to it; another process only
	// makes it useless, through ForgetSentBlocks, which the holder
	// check sees on the next batch.
	sent *sentBlocks

	// refsWithheld is whether the last acknowledgement this process
	// received withheld block_refs. The stored handshake says the same
	// unless storing it failed, and a batch built on a stored yes the
	// service has since taken back could refer to what it cannot put
	// back.
	refsWithheld bool
}

// New validates the wiring and builds an uploader.
func New(deps Deps) (*Uploader, error) {
	if deps.Spool == nil || deps.Service == nil || deps.DeviceToken == nil || deps.Dir == "" || deps.RejectedDir == "" {
		return nil, errors.New("upload: spool, service, device token source, state dir, and rejected dir are required")
	}
	if deps.Run == nil {
		deps.Run = func() batch.Run { return batch.Run{} }
	}
	if deps.Withdrawn == nil {
		deps.Withdrawn = func(string) bool { return false }
	}
	if deps.Logf == nil {
		deps.Logf = func(string, ...any) {}
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.OmitImagesAndDocuments == nil {
		deps.OmitImagesAndDocuments = func() bool { return false }
	}
	u := &Uploader{deps: deps, abandon: make(chan struct{})}
	u.abandonAttempts = sync.OnceFunc(func() { close(u.abandon) })
	return u, nil
}

// ErrClosed reports a flush asked after Close was asked, or one that
// Close stopped before it uploaded a batch: this uploader is doing, or
// has done, its last work and refuses to start more.
var ErrClosed = errors.New("upload: the uploader has shut down")

// errBudgetSpent reports a flush that stopped because the budget it
// runs on ran out. Nothing is lost by it: records stay in the spool and
// a batch already offered keeps its pending id, so the next flush
// resends it under that id rather than a fresh one.
var errBudgetSpent = errors.New("upload: the flush ran out of its budget; what it did not upload stays in the spool for the next flush")

// errCutOff reports an attempt that Close stopped in flight because it
// outlasted Close's budget. It is not an answer of the service and
// records none: the batch keeps its pending id and waits in the spool
// for whoever flushes next.
var errCutOff = errors.New("upload: the uploader shut down during the upload; the batch stays in the spool, under its batch id, for the next flush")

// Flush uploads what the spool holds. Unforced, it first checks the
// thresholds; forced, it uploads regardless. Either way a flush that
// starts drains the spool to empty, one bounded batch at a time, and
// stops at the first failure with everything unacknowledged still on
// disk for the next attempt.
//
// The result's Outcome stays authoritative when Flush also returns an
// error: the disposition of the batch the flush stopped at decides it,
// and a batch whose disposition asks for nothing but another attempt
// carries no outcome at all — never a leftover in-progress one. Readers
// act on the outcome first.
func (u *Uploader) Flush(ctx context.Context, force bool) (Result, error) {
	return u.locked(ctx, flushMode{ignoreThreshold: force, ignoreGates: force})
}

// FlushRecords uploads what the spool holds as soon as it holds any
// record read from a session file, however new: it is the flush a
// session's end, or a session gone quiet, asks for. Every gate and
// the backoff still stand, and the thresholds for recorded calls
// still hold a spool that carries only those.
func (u *Uploader) FlushRecords(ctx context.Context) (Result, error) {
	return u.locked(ctx, flushMode{recordsDue: true})
}

// locked runs one flush under the uploader's lock and the closing
// gate, and reports a failed flush's outcome from the disposition it
// reached.
func (u *Uploader) locked(ctx context.Context, mode flushMode) (Result, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closing.Load() {
		return Result{}, ErrClosed
	}
	res, err := u.flush(ctx, mode, time.Time{})
	if err != nil {
		res.Outcome, res.Standing = "", Standing{}
		u.reportDisposition(&res)
	}
	return res, err
}

// reportDisposition derives a failed flush's outcome from the
// disposition its last batch reached, reading the gates that
// disposition raised rather than the answer again. A condition
// therefore reports identically on the flush that discovers it and on
// every automatic flush after — the two readings are one reading.
//
// Ack is silent here: a flush that acknowledged a batch and then failed
// at something local has not uploaded successfully, and only a flush
// that runs to the end may say it did.
func (u *Uploader) reportDisposition(res *Result) {
	switch res.Disposition {
	case PauseUploads:
		u.reportUpgradeGate(res)
	case PauseUploadsAuthorize:
		u.reportAuthorizationGate(res)
	case Quarantine:
		res.Outcome = Rejected
	case RetrySameID:
		// Nothing on disk changed, so the only thing left to report is
		// what the attempt left behind — a gate, or a pause — which is
		// exactly what the next automatic flush will refuse to start on.
		// The pause after a failed attempt is the one exception: the
		// failure is this flush's answer, and the error carries it, while
		// the pause is for the automatic flushes after it. Reporting the
		// pause here would read a 5xx under --force as a working state.
		if !u.reportAccountGate(res) && !u.reportCredentialGate(res) {
			if u.reportBackoff(res) && res.Standing.Reason == AttemptFailed {
				res.Outcome, res.Standing = "", Standing{}
			}
		}
	case Ack:
	}
}

// reportUpgradeGate, reportAuthorizationGate, reportAccountGate,
// reportCredentialGate, and reportBackoff are the one reading of each
// condition: what it is called and what the service said when it was
// raised. The flush that raises a condition and the flush that is
// stopped by one report through the same five, so the user is never
// told two different things about one refusal.
func (u *Uploader) reportUpgradeGate(res *Result) {
	res.Outcome, res.Standing = UpgradeRequired, u.upgradeGate
}

func (u *Uploader) reportAuthorizationGate(res *Result) {
	res.Outcome, res.Standing = AuthorizationRequired, u.authorizationGate
}

func (u *Uploader) reportAccountGate(res *Result) bool {
	if !u.accountGate.Held() {
		return false
	}
	res.Outcome, res.Standing = Paused, u.accountGate
	return true
}

func (u *Uploader) reportCredentialGate(res *Result) bool {
	if !u.credentialGate.Held() {
		return false
	}
	res.Outcome, res.Standing = Paused, u.credentialGate
	return true
}

// refuseCredential, refuseAccess, and refuseAccount raise what one
// refused attempt leaves behind and record it where a surface in
// another process reads what stops uploads. One attempt gets one
// answer, so each drops what the others left: a device reading that it
// is both refused a credential and waiting out an endpoint refusal
// would be reading one of the two off an attempt that is no longer the
// latest word.
//
// refuseCredential holds its gate against the token that was refused,
// so asking with a new credential is a new question. Nothing here
// retries it: the remedy is `trajector login`.
func (u *Uploader) refuseCredential(token string) {
	u.accountGate = Standing{}
	u.credentialGate, u.refusedToken = Standing{Reason: CredentialRefused}, token
	u.refusals = 0
	u.noteCredentialRefused()
}

// refuseAccess lengthens the wait with each consecutive refusal, so
// asking again is bounded rather than abandoned.
func (u *Uploader) refuseAccess() {
	u.accountGate = Standing{}
	u.credentialGate, u.refusedToken = Standing{}, ""
	u.refusals++
	u.noteAccessRefused(doublingBackoff(u.refusals))
}

// refuseAccount holds automatic uploads until a forced flush, a fresh
// process or a new pairing finds the service taking uploads again. Like
// refuseCredential it holds its gate against the token that was
// refused. It is also the latest word about the account, so it replaces
// a step the service earlier asked this account to complete.
func (u *Uploader) refuseAccount(token, message string) {
	u.accountGate = Standing{Reason: AccountRefused, Message: message}
	u.authorizationGate = Standing{}
	u.credentialGate, u.refusedToken = Standing{}, token
	u.refusals = 0
	u.noteAccountRefused(message)
}

func (u *Uploader) reportBackoff(res *Result) bool {
	s, ok := loadBackoff(u.deps.Dir, u.deps.Now())
	if ok {
		res.Outcome, res.Standing = Deferred, s
	}
	return ok
}

// Close runs the uploader's last flush within budget, and then refuses
// every later Flush with ErrClosed. This flush skips the byte and age
// thresholds: they exist to spare an uploader that will run again
// shortly, and there is no next automatic flush from this process. A
// project recorded without a proxy brings one up for nothing else, so
// what the thresholds hold back here waits on disk for the next prompt,
// which may be days away.
//
// Every gate and the backoff still stand. A service that refused this
// build, this account or this device has answered, and leaving on the
// way out is no reason to ask again.
//
// Close must be called while this process still holds whatever excludes
// a successor flusher (for the proxy, its listen port): a flush already
// running when Close is called ends under the same lock, so once Close
// returns, no upload activity from this process can overlap a
// successor's.
//
// Because the exclusion is held for exactly as long as this call runs,
// the budget is what the caller is willing to keep a successor waiting,
// and the whole of Close runs inside it: a flush already running stops
// at its next batch, and when the attempt it is on outlasts the budget
// that attempt is cut off. It is measured on the wall clock — no
// injected clock can shorten a successor's wait — and what it does not
// manage to upload stays in the spool, with its batch id pinned, for
// whoever flushes next. Building a batch is not interruptible, so a
// flush that is masking one when the budget runs out still finishes
// that before it stops.
func (u *Uploader) Close(ctx context.Context, budget time.Duration) error {
	deadline := time.Now().Add(budget)
	u.closing.Store(true)
	u.lockBy(deadline)
	defer u.mu.Unlock()
	if u.closed {
		return nil
	}
	u.closed = true
	_, err := u.flush(ctx, flushMode{ignoreThreshold: true, final: true}, deadline)
	return err
}

// lockBy takes the uploader's lock, cutting off the attempt in flight
// when the lock is not free by the deadline.
func (u *Uploader) lockBy(deadline time.Time) {
	locked := make(chan struct{})
	go func() {
		u.mu.Lock()
		close(locked)
	}()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-locked:
	case <-timer.C:
		u.abandonAttempts()
		<-locked
	}
}

// flushMode names the two checks a flush can waive, separately. A
// forced flush waives both; the flush on the way out waives only the
// threshold, because a gate or a backoff is an answer the service
// already gave and asking again on exit would press a service that has
// refused.
type flushMode struct {
	// ignoreThreshold uploads whatever the spool holds, however little
	// and however new.
	ignoreThreshold bool
	// ignoreGates uploads past every gate that stands — upgrade,
	// authorization, account, credential — and past the report backoff.
	// This is the recovery path: the user asked for the attempt the gate
	// suppressed.
	ignoreGates bool
	// recordsDue treats the thresholds for records read from session
	// files as reached: any such record in the spool starts the flush.
	// The thresholds for recorded calls still hold a spool without one.
	recordsDue bool
	// final is the flush Close runs: the one flush that does not stop
	// between batches once Close is asked, since it is Close's own.
	final bool
}

// flush is Flush without the lock and the closing gate. A zero deadline
// is a flush with no budget: it runs until the spool is drained, an
// attempt fails, or Close is asked.
func (u *Uploader) flush(ctx context.Context, mode flushMode, deadline time.Time) (Result, error) {
	res := Result{Outcome: Empty}

	token, err := u.deps.DeviceToken()
	if err != nil {
		return res, fmt.Errorf("upload: reading device token: %w", err)
	}
	if token == "" {
		res.Outcome, res.Standing = Paused, Standing{Reason: SignedOut}
		return res, nil
	}
	// The token is read on every flush, so a device paired again while
	// this process runs is offering a different credential by the next
	// automatic flush — and the refusals that were answered about the
	// old one stop standing there and then.
	if (u.credentialGate.Held() || u.accountGate.Held()) && token != u.refusedToken {
		u.credentialGate, u.accountGate, u.refusedToken = Standing{}, Standing{}, ""
		if err := ClearCredentialRefusal(u.deps.Dir); err != nil {
			u.deps.Logf("upload: clearing the credential refusal: %v", err)
		}
		if err := ClearAccountRefusal(u.deps.Dir); err != nil {
			u.deps.Logf("upload: clearing the account refusal: %v", err)
		}
	}
	if !mode.ignoreGates {
		if u.upgradeGate.Held() {
			u.reportUpgradeGate(&res)
			return res, nil
		}
		// The upgrade gate is reported first when both are held: a build
		// the service refuses cannot upload however the account stands, so
		// telling the user to go authorize would send them to finish
		// something that changes nothing until they also upgrade.
		if u.authorizationGate.Held() {
			u.reportAuthorizationGate(&res)
			return res, nil
		}
		if u.reportAccountGate(&res) {
			return res, nil
		}
		if u.reportCredentialGate(&res) {
			return res, nil
		}
		if u.reportBackoff(&res) {
			return res, nil
		}
	}

	// A pending batch is finished before anything else: its id was
	// already offered to the service, and only its acknowledgement (or
	// the disappearance of its records) releases it.
	if err := u.resendPending(ctx, token, &res, deadline); err != nil {
		return res, err
	}

	handshake := LoadHandshake(u.deps.Dir)
	flushBytes := flushBytesOf(handshake)
	flushAge := time.Duration(handshake.FlushAgeSeconds) * time.Second
	if flushAge <= 0 {
		flushAge = defaultFlushAge
	}

	if res.Batches == 0 && !mode.ignoreThreshold {
		usage := u.deps.Spool.Usage()
		if usage == 0 {
			return res, nil
		}
		if usage < flushBytes && u.spoolAge() < flushAge && !u.recordsDue(handshake, mode) {
			res.Outcome = BelowThreshold
			return res, nil
		}
	}

	for {
		// Once Close is asked, a flush that is not Close's own sends no
		// further batch: what it acknowledged stands, and the rest of
		// the spool is for Close's final flush, or the next flusher, to
		// send. A flush stopped before it acknowledged anything reports
		// that Close stopped it: an empty outcome would read as an empty
		// spool.
		if !mode.final && u.closing.Load() {
			if res.Batches == 0 {
				return res, ErrClosed
			}
			break
		}
		waiting, err := u.deps.Spool.List()
		if err != nil {
			return res, fmt.Errorf("upload: reading the spool: %w", err)
		}
		if len(waiting) == 0 {
			break
		}
		l, err := newLease(u.deps.Dir)
		if err != nil {
			return res, fmt.Errorf("upload: %w", err)
		}
		found, err := u.send(ctx, token, l, inSendingOrder(waiting), batch.Limits{Uploaded: flushBytes, Alone: maxAloneBytes, Most: maxBatchBytes}, &res, deadline)
		if err != nil {
			return res, err
		}
		if !found {
			break
		}
	}
	if res.Batches > 0 {
		res.Outcome = Uploaded
	}
	return res, nil
}

// resendPending re-uploads the persisted pending batch from whichever
// of its records still exist. The batch id is reused verbatim: if the
// earlier attempt was ingested and only the acknowledgement was lost,
// the service recognizes the id and does not ingest it again. All of them
// go, whatever they come to now: the id stands for the whole batch.
func (u *Uploader) resendPending(ctx context.Context, token string, res *Result, deadline time.Time) error {
	l, ok, err := resumeLease(u.deps.Dir)
	if unreadable, isUnreadable := errors.AsType[*unreadablePendingError](err); isUnreadable {
		return u.discardUnreadablePending(unreadable.raw)
	}
	if err != nil {
		return fmt.Errorf("upload: reading the pending batch: %w", err)
	}
	if !ok {
		return nil
	}
	// The id is the half of what the lease pinned that a listing answers,
	// so only this batch's records are read, never the whole spool. wants
	// settles the slot on the records read.
	waiting, err := u.deps.Spool.List()
	if err != nil {
		return fmt.Errorf("upload: reading the spool: %w", err)
	}
	wanted := l.ids()
	waiting = slices.DeleteFunc(waiting, func(e spool.Entry) bool { return !wanted[e.ID] })
	_, err = u.send(ctx, token, l, inSendingOrder(waiting), batch.Limits{}, res, deadline)
	return err
}

// flushBytesOf is how much one batch takes under the thresholds the
// service stated.
func flushBytesOf(h platform.Handshake) int64 {
	if h.FlushBytes <= 0 {
		return defaultFlushBytes
	}
	return h.FlushBytes
}

// inSendingOrder puts the rawcalls first, one session after another,
// and each session's oldest first. The session of the oldest rawcall
// leads, so one that keeps recording cannot hold back what another
// recorded earlier. A rawcall the day index gives no session is a group
// of its own.
func inSendingOrder(waiting spool.Entries) spool.Entries {
	type group struct{ session, id string }
	groupOf := func(e spool.Entry) group {
		if e.SessionKey == "" {
			return group{id: e.ID}
		}
		return group{session: e.SessionKey}
	}
	older := func(a, b spool.Entry) int {
		return cmp.Or(a.Timestamp.Compare(b.Timestamp), cmp.Compare(a.ID, b.ID))
	}
	isRawcall := func(e spool.Entry) bool { return e.Kind == envelope.KindRawcall }

	oldest := map[group]spool.Entry{}
	for _, e := range waiting {
		if !isRawcall(e) {
			continue
		}
		if first, ok := oldest[groupOf(e)]; !ok || older(e, first) < 0 {
			oldest[groupOf(e)] = e
		}
	}
	slices.SortStableFunc(waiting, func(a, b spool.Entry) int {
		switch {
		case isRawcall(a) && isRawcall(b):
			return cmp.Or(older(oldest[groupOf(a)], oldest[groupOf(b)]), older(a, b))
		case isRawcall(a):
			return -1
		case isRawcall(b):
			return 1
		}
		return 0
	})
	return waiting
}

// intake reads the records of one batch from the spool, each only when
// the batch asks for it. It leaves out every record whose project has
// since withdrawn consent, and names it in withdrawn. err is what
// stopped the reading, nil when the batch took all it wanted.
type intake struct {
	u         *Uploader
	l         lease
	waiting   spool.Entries
	found     bool
	withdrawn spool.Entries
	err       error
}

func (in *intake) records(yield func(spool.Entry) bool) {
	for _, e := range in.waiting {
		e, present, err := e.Load()
		if err != nil {
			in.err = err
			return
		}
		if !present || in.l.resumed && !in.l.wants(e) {
			continue
		}
		in.found = true
		if hash, ok := envelope.ProjectIDHashOf(e.Raw); ok && in.u.deps.Withdrawn(hash) {
			e.Raw = nil
			in.withdrawn = append(in.withdrawn, e)
			continue
		}
		if !yield(e) {
			return
		}
	}
}

// discardUnreadablePending is the recovery for a pending file whose
// bytes stopped parsing: without them the batch id they pinned is lost,
// and keeping the file only fails every flush until someone deletes it
// by hand. Discarding is deliberately narrow — only the positive
// cannot-parse classification reaches here, never a read failure — and
// it is not free: the batch's records are still in the spool and upload
// again under a fresh id, so if the service stored the earlier attempt
// and only its acknowledgement was lost, that batch may be kept twice.
// The bytes are preserved beside the live file, and the trade is stated
// in the log.
func (u *Uploader) discardUnreadablePending(raw []byte) error {
	if err := setAsideUnreadablePending(u.deps.Dir, raw); err != nil {
		return fmt.Errorf("upload: the pending batch record is unreadable and could not be set aside: %w", err)
	}
	u.deps.Logf("upload: warning: the pending batch record was unreadable and was set aside as %s; its rawcalls stay in the spool and upload under a fresh batch id — if the service already stored that batch and only its acknowledgement was lost, it may be stored twice", pendingUnreadableName)
	return nil
}

// run is the metadata the next batch carries: what the caller supplies
// about the device, and what only the uploader knows about its own
// attempts.
func (u *Uploader) run() batch.Run {
	r := u.deps.Run()
	r.UploadFailuresSinceLastAck = u.failedAttempts
	r.UploadLastFailureClass = string(u.lastFailure)
	return r
}

// send builds, uploads, and settles one batch: on acknowledgement the
// records leave the spool, the lease is settled, and the handshake is
// applied. Failures leave the spool and the lease exactly as they were
// — except records the build itself refused, which move to the rejected
// store so one unreadable file cannot stall every upload behind it.
//
// The batch takes records from waiting, in order, until it reaches one
// of limits. found reports whether the spool still held any of them.
func (u *Uploader) send(ctx context.Context, token string, l lease, waiting spool.Entries, limits batch.Limits, res *Result, deadline time.Time) (found bool, err error) {
	if !deadline.IsZero() && time.Until(deadline) <= 0 {
		// Checked before the batch is built: building masks every record,
		// which can take longer than the budget had left.
		return false, errBudgetSpent
	}
	holder := u.holder(token, LoadHandshake(u.deps.Dir).BlockRefsEpoch)
	in := &intake{u: u, l: l, waiting: waiting}
	b, refused, err := batch.Build(l.id(), u.deps.Now(), u.deps.Version, in.records, limits, u.run(), u.blockPolicy(holder))
	if in.err != nil {
		return in.found, fmt.Errorf("upload: reading the spool: %w", in.err)
	}
	if err := u.dropWithdrawn(in.withdrawn); err != nil {
		return in.found, fmt.Errorf("upload: %w", err)
	}
	if err != nil {
		u.noteAttempt(err)
		return in.found, fmt.Errorf("upload: %w", err)
	}
	if err := u.setAside(l.id(), refused, res); err != nil {
		u.noteAttempt(err)
		return in.found, fmt.Errorf("upload: %w", err)
	}
	if len(b.Packed) == 0 {
		// Every record of this batch was set aside, withdrawn, or already
		// gone. Nothing rides under this id anymore, and the records are
		// out of the spool, so no later flush can re-upload them under a
		// fresh id: the lease has nothing left to protect.
		return in.found, l.release()
	}
	if !l.resumed {
		if err := l.pin(b.Packed); err != nil {
			return true, fmt.Errorf("upload: %w", err)
		}
	}
	if b.Size > maxBatchBytes {
		details := fmt.Sprintf("%d MiB before compression, and one batch may hold %d", (b.Size+1<<20-1)>>20, maxBatchBytes>>20)
		res.Disposition, err = u.setBatchAside(l, b.Packed, CauseTooLarge, details)
		return true, err
	}
	// One attempt's budget normally scales with the batch and with the
	// attempts that timed out before it, up to a cap wide enough for a
	// large batch on a slow link. A flush running on a budget of its own
	// gets whatever is left of that instead: its caller holds something
	// a successor is waiting for, so an attempt that would outlast the
	// budget is cut off there, and its batch — id already pinned — waits
	// in the spool for the next flush.
	budget := platform.UploadBudget(int64(len(b.Envelope))+int64(b.Records.Len()), u.timeouts)
	if !deadline.IsZero() {
		if budget = min(budget, time.Until(deadline)); budget <= 0 {
			return true, errBudgetSpent
		}
	}
	// A flush without a budget of its own is still cut off when Close
	// has waited its budget out: see lockBy. That cut is this process
	// leaving, not the service answering, so it is settled as neither a
	// failure nor a timeout — a wait recorded for it would be read by
	// the next flusher as the service's word.
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go func() {
		select {
		case <-u.abandon:
			stop(errCutOff)
		case <-ctx.Done():
		}
	}()
	ack, err := u.deps.Service.UploadBatch(ctx, token, b.ID, b.Envelope, b.Records, budget)
	if err != nil && errors.Is(context.Cause(ctx), errCutOff) {
		return true, errCutOff
	}
	u.noteAttempt(err)
	if err != nil {
		res.Disposition, err = u.settleFailure(token, l, b.Packed, err)
		return true, err
	}
	res.Disposition = Ack
	u.upgradeGate, u.authorizationGate, u.accountGate, u.credentialGate = Standing{}, Standing{}, Standing{}, Standing{}
	u.refusedToken = ""
	u.timeouts, u.refusals, u.failures = 0, 0, 0
	u.failedAttempts, u.lastFailure = 0, Flowing

	if err := l.settle(u.deps.Spool, b.Packed); err != nil {
		return true, fmt.Errorf("upload: %w", err)
	}

	res.Batches++
	res.Records += len(b.Packed)
	u.applyHandshake(ack.Handshake)
	u.refsWithheld = !ack.Handshake.BlockRefs
	// The holder after the acknowledgement is named by the epoch it
	// states, not by the stored one: storing it is best-effort, and a
	// new epoch taken for the old one would remember this batch's
	// payloads under a holder that may no longer have them.
	u.noteSentBlocks(l, ack.Handshake, b.Originals, holder, u.holder(token, ack.Handshake.BlockRefsEpoch))
	u.noteUpload(Receipt{
		BatchID: ack.BatchID,
		Records: len(b.Packed),
		Bytes:   int64(len(b.Envelope) + b.Records.Len()),
		At:      u.deps.Now().UTC(),
	})
	return true, nil
}

// blockPolicy is what one batch does with its image and document
// payloads. References are written only when the last acknowledgement
// said the service puts them back — as stored, and as this process
// received it, since storing it may have failed — and only to the
// service that said it.
//
// Within the batch a copy then refers to an earlier one whichever
// account the batch goes to: the service takes a batch whole, with the
// payload the reference points at. A reference to what an earlier batch
// carried also needs the record of sent payloads to be about the holder
// this batch goes to. A retry may refer as well: whichever attempt the
// service keeps can be read back whole.
func (u *Uploader) blockPolicy(holder string) mediablock.Policy {
	policy := mediablock.Policy{Omit: u.deps.OmitImagesAndDocuments()}
	if u.refsWithheld || !resolvesRefs(u.deps.Dir, u.deps.Service.BaseURL()) {
		return policy
	}
	policy.Sent = func(string, string) bool { return false }
	if sent := u.sentBlocks(); sent.Holder == holder {
		policy.Sent = sent.has
	}
	return policy
}

// holder names where this device's batches go under the service epoch
// given; see sentBlocks.
func (u *Uploader) holder(token, serviceEpoch string) string {
	return holderOf(u.deps.Dir, u.deps.Service.BaseURL(), token, serviceEpoch)
}

// noteSentBlocks settles the record of sent payloads after an
// acknowledgement. built is the holder the batch was built for, and now
// the holder after its acknowledgement.
//
// A record about a holder other than now is emptied first, whatever the
// acknowledgement says: the holder it names may come back, a service
// that stopped stating its epoch and states the old one again, and what
// it held may have gone in between. The record never comes back to
// life.
//
// The payloads the batch carried in full are then remembered, but only
// when the acknowledgement said the service puts references back, when
// nothing changed the holder while the batch was on its way (the
// service may have taken away what it carried as well), and when this
// was the batch's first attempt: the service may have kept an earlier
// attempt and ignored this one, and the earlier attempt could have
// carried a placeholder where this one carried the payload.
// Bookkeeping only — a failure to persist costs nothing but the next
// copies going up in full.
func (u *Uploader) noteSentBlocks(l lease, h platform.Handshake, originals []mediablock.Original, built, now string) {
	sent := u.sentBlocks()
	changed := false
	if sent.Holder != now {
		*sent = sentBlocks{Holder: now}
		changed = true
	}
	if h.BlockRefs && built == now && !l.resumed && len(originals) > 0 {
		sent.add(originals)
		changed = true
	}
	if !changed {
		return
	}
	if err := sent.save(u.deps.Dir); err != nil {
		u.deps.Logf("upload: persisting which image and document payloads were sent: %v", err)
	}
}

func (u *Uploader) sentBlocks() *sentBlocks {
	if u.sent == nil {
		u.sent = loadSentBlocks(u.deps.Dir)
	}
	return u.sent
}

// dropWithdrawn deletes from the spool the records a batch left out
// because their project has since withdrawn consent.
//
// Withdrawal is enforced in two processes that cannot order themselves
// against each other: the proxy re-reads the routing table when it
// writes a capture — through a cache with a lifetime of its own — while
// `disable` deletes the project's spooled records from a separate,
// short-lived process. A streamed exchange whose response closes just
// after a revoke is written on a stale verdict, and if disable's scan
// has already swept the day directory that record stays. Nothing looked
// at it again, because the uploader did not consult consent, so it
// shipped: data captured after the user withdrew.
//
// The consent store is the durable record of the decision and outlives
// both processes, so the last door out asks it. It is a gate, never an
// oracle to guess with: a record no project can be read out of, and a
// store that cannot be read, both count as not withdrawn — deleting
// captured data on a failed read is the worse error. 2026-08-25.
func (u *Uploader) dropWithdrawn(withdrawn spool.Entries) error {
	if len(withdrawn) == 0 {
		return nil
	}
	if err := u.deps.Spool.DeleteEntries(withdrawn); err != nil {
		return fmt.Errorf("deleting %d record(s) of a project that withdrew consent: %w", len(withdrawn), err)
	}
	u.deps.Logf("upload: deleted %d record(s) captured for a project that has since withdrawn consent; they were never sent", len(withdrawn))
	return nil
}

// setAside quarantines the records a build refused — no batch can
// carry them. They are preserved, not deleted: like a service-rejected
// batch they wait for the user, and everything queued behind them
// uploads again.
func (u *Uploader) setAside(batchID string, refused []batch.Refusal, res *Result) error {
	if len(refused) == 0 {
		return nil
	}
	entries := make(spool.Entries, 0, len(refused))
	for _, r := range refused {
		entries = append(entries, r.Entry)
	}
	rej := Rejection{
		BatchID: batchID,
		Records: len(refused),
		Cause:   CauseUnreadable,
		Details: fmt.Sprintf("record %s: %v", refused[0].ID(), refused[0].Err),
		At:      u.deps.Now().UTC(),
	}
	if err := quarantine(u.deps.RejectedDir, u.deps.Spool, rej, entries); err != nil {
		return fmt.Errorf("setting aside %d unreadable record(s): %w", len(refused), err)
	}
	res.SetAside = append(res.SetAside, rej)
	u.deps.Logf("upload: set aside %d unreadable record(s) under %s; they were never sent — run `trajector doctor` to inspect them",
		len(refused), filepath.Join(u.deps.RejectedDir, batchID))
	if u.deps.OnUnmaskableRecord != nil && unmaskable(refused) {
		u.deps.OnUnmaskableRecord()
	}
	return nil
}

// unmaskable reports whether any refusal was a record this build could
// not mask, as opposed to bytes that read back as no record at all. A
// segment whose last line is cut is the one such case today.
func unmaskable(refused []batch.Refusal) bool {
	for _, r := range refused {
		if errors.Is(r.Err, redact.ErrIncompleteLine) {
			return true
		}
	}
	return false
}

// settleFailure reads one failed upload as the contract reads it: every
// answer the service can give is one row of the closed Disposition set,
// and this is the single place that maps an answer to its row and
// carries the row out. RetrySameID is the widest row: it is the default
// — for network errors and for anything else without an arm — and it is
// also what the arms below return whenever nothing on disk may change.
// The disposition is a promise about the data, so it holds for all of
// them: the spool and the pending record stay, and the next flush
// retries under the same id. What separates the rows that return it is
// what they leave in this process: a pause to wait out, or a gate only
// a person can open. The default leaves a pause too: an answer of no
// class is one the next tick would most likely meet again, and every
// retry builds and masks the batch anew, which is the costliest thing
// this process does.
//
// The authorization row stays above the rejection row, the same order
// the answer classes are decided in: a refusal for want of a step the
// account has to complete that reached the rejection row would
// quarantine a user's data over a condition they resolve elsewhere,
// which is the one mistake that row exists to prevent.
func (u *Uploader) settleFailure(token string, l lease, packed spool.Entries, err error) (Disposition, error) {
	id := l.id()
	var upgrade *platform.UpgradeRequiredError
	var unauthorized *platform.DataAuthorizationRequiredError
	var credential *platform.CredentialRefusedError
	var access *platform.AccessRefusedError
	var account *platform.AccountRefusedError
	var limited *platform.RateLimitedError
	var rejected *platform.BatchRejectedError
	var timedOut *platform.UploadTimeoutError
	switch {
	case errors.As(err, &timedOut):
		// Retrying a too-slow upload on the same terms would pin this
		// batch at the queue head until the spool fills. Each consecutive
		// timeout doubles the next attempt's budget and the pause before
		// an automatic flush tries again.
		u.timeouts++
		pause := doublingBackoff(u.timeouts)
		u.noteBackoff(TimedOut, u.deps.Now().Add(pause))
		return RetrySameID, fmt.Errorf("upload: batch %s: %w; the next attempt waits %s and allows more time", id, err, pause)
	case errors.As(err, &upgrade):
		// The data is fine; this client is too old. Automatic flushes
		// stop so the batch is not re-uploaded pointlessly every minute.
		u.upgradeGate = versionStanding(true, upgrade.MinClientVersion, upgrade.Message, u.deps.Version)
		u.noteUpgradeRequired(upgrade.MinClientVersion, upgrade.Message)
		return PauseUploads, fmt.Errorf("upload: batch %s: %w", id, err)
	case errors.As(err, &unauthorized):
		// The data is fine and so is this build; the account has a step
		// to complete on the web. Automatic flushes stop so the
		// batch is not re-offered pointlessly every minute, and nothing is
		// quarantined — the user fixes this on the web, not here.
		u.accountGate = Standing{}
		u.authorizationGate = Standing{
			Reason:       AuthorizationGate,
			AuthorizeURL: unauthorized.AuthorizeURL,
			Message:      unauthorized.Message,
		}
		u.noteAuthorizationRequired(unauthorized.AuthorizeURL, unauthorized.Message)
		return PauseUploadsAuthorize, fmt.Errorf("upload: batch %s: %w", id, err)
	// None of the next three answers is about the batch, so nothing is
	// quarantined and the id stays pinned. They part on where the remedy is.
	// A refused account is answered by the service alone, and the answer
	// says so, so it takes a gate that only a forced flush, a fresh process
	// or a new pairing asks past. A refused credential is answered on this
	// machine and nowhere else, by `trajector login`, so it takes a gate
	// held against the token that was refused: the next flush under a new
	// pairing walks through, and an acknowledged forced flush clears it. A
	// refused endpoint is answered by whatever sits in front of the service,
	// which can stop refusing without anything here changing, so it takes a
	// widening wait: the client has no way to learn the refusal ended except
	// by asking again. The wait costs the user up to a quarter of an hour of
	// delay after the refusal really ends; a gate there cost far more — one
	// transient refusal stopped every upload for as long as the process
	// lived, until the spool filled and recording stopped with it
	// (2026-09-20).
	case errors.As(err, &account):
		u.refuseAccount(token, account.Message)
		return RetrySameID, fmt.Errorf("upload: batch %s: %w", id, err)
	case errors.As(err, &credential):
		u.refuseCredential(token)
		return RetrySameID, fmt.Errorf("upload: batch %s: %w", id, err)
	case errors.As(err, &access):
		u.refuseAccess()
		return RetrySameID, fmt.Errorf("upload: batch %s: %w", id, err)
	case errors.As(err, &limited):
		// RetryAfter arrives already capped by the platform package. A
		// rate limit that names no pause still demanded one: without a
		// default, automatic flushes would keep their full cadence
		// against a service that just asked them to slow down.
		pause := limited.RetryAfter
		if pause <= 0 {
			pause = defaultRateLimitPause
			err = fmt.Errorf("%w; automatic flushes wait %s", err, pause)
		}
		u.noteBackoff(RateLimited, u.deps.Now().Add(pause))
		return RetrySameID, fmt.Errorf("upload: batch %s: %w", id, err)
	case errors.As(err, &rejected):
		// The service says this batch can never be accepted. Move its
		// records aside so the uploads behind it flow again; nothing is
		// deleted, and status/doctor keep pointing at it.
		details := rejected.Status
		if rejected.Details != "" {
			details += ": " + rejected.Details
		}
		return u.setBatchAside(l, packed, CauseRefused, details)
	}
	// A 5xx, a refused or reset connection, a name that did not resolve,
	// an error on this machine before the request was sent, a 2xx that
	// did not echo the batch id: each retry builds and masks the whole
	// batch again, so the next automatic attempt waits. The wait doubles
	// as it does after a timeout; a forced flush still asks at once.
	u.failures++
	pause := doublingBackoff(u.failures)
	u.noteBackoff(AttemptFailed, u.deps.Now().Add(pause))
	return RetrySameID, fmt.Errorf("upload: batch %s: %w; the next attempt waits %s", id, err, pause)
}

func (u *Uploader) setBatchAside(l lease, packed spool.Entries, cause Cause, details string) (Disposition, error) {
	rej := Rejection{BatchID: l.id(), Records: len(packed), Cause: cause, Details: details, At: u.deps.Now().UTC()}
	aside := &rejectedError{rej: rej, dir: filepath.Join(u.deps.RejectedDir, rej.BatchID)}
	moved, err := l.quarantine(u.deps.RejectedDir, u.deps.Spool, rej, packed)
	if !moved {
		// The lease stands: the next flush meets the same answer and
		// tries the move again under the same id.
		return RetrySameID, fmt.Errorf("upload: batch %s (%s) could not be set aside: %w", rej.BatchID, details, err)
	}
	if err != nil {
		return Quarantine, fmt.Errorf("upload: releasing batch %s after setting it aside: %w", rej.BatchID, err)
	}
	u.noteRejection(rej)
	return Quarantine, aside
}

// applyHandshake persists what the service said and puts the spool
// quota into effect at once. A zero field means the service left that
// setting alone, so the acknowledgement merges over the stored
// handshake instead of replacing it. Bookkeeping only — a failure to
// persist costs nothing but the next flush using older settings.
func (u *Uploader) applyHandshake(h platform.Handshake) {
	merged := mergeAck(LoadHandshake(u.deps.Dir), h)
	u.deps.Spool.SetQuota(merged.SpoolQuotaBytes)
	if err := saveHandshake(u.deps.Dir, storedHandshake{
		Handshake:     merged,
		ServiceDigest: serviceDigest(u.deps.Service.BaseURL()),
		ReceivedAt:    u.deps.Now().UTC(),
	}); err != nil {
		u.deps.Logf("upload: persisting the service handshake: %v", err)
	}
}

// spoolAge is how long the oldest stored record has waited.
func (u *Uploader) spoolAge() time.Duration {
	oldest, ok := u.deps.Spool.OldestEntry()
	if !ok {
		return 0
	}
	return u.deps.Now().Sub(oldest)
}

// recordsDue reports whether the records read from session files ask
// for a flush on their own: there are any and the mode says they are
// due, or they have crossed their own size or age threshold. The
// handshake's figures win over the defaults, as they do for recorded
// calls.
func (u *Uploader) recordsDue(handshake platform.Handshake, mode flushMode) bool {
	oldest, ok := u.deps.Spool.OldestRecord()
	if !ok {
		return false
	}
	if mode.recordsDue {
		return true
	}
	bytes := cmp.Or(handshake.SegmentFlushBytes, defaultSegmentFlushBytes)
	age := time.Duration(handshake.SegmentFlushAgeSeconds) * time.Second
	if age <= 0 {
		age = defaultSegmentFlushAge
	}
	return u.deps.Spool.RecordsUsage() >= bytes || u.deps.Now().Sub(oldest) >= age
}

// backoffStart and backoffCap bound every wait this client doubles: the
// first one, and the longest the doubling reaches. The cap is what keeps
// backing off from muting automatic uploads for good.
const (
	backoffStart = time.Minute
	backoffCap   = 15 * time.Minute
)

// defaultRateLimitPause is how long automatic flushes hold off after a
// rate limit that names no Retry-After: long enough to actually shed
// load, short enough to resume promptly once the limit lifts. A service
// wanting a different pause names one.
const defaultRateLimitPause = 5 * time.Minute

// doublingBackoff is how long automatic flushes hold off after the nth
// consecutive answer of one kind: doubling from backoffStart, so
// neither a struggling link nor something refusing in front of the
// service is asked again every flush tick. A timed-out attempt, a
// refused endpoint and an attempt that failed with an answer of no
// other class share it because they are the same shape of answer —
// nothing on this machine ends any of them, so the only move left is to
// ask again later, and the only cost worth bounding is how often.
func doublingBackoff(n int) time.Duration {
	pause := backoffStart
	for ; n > 1 && pause < backoffCap; n-- {
		pause *= 2
	}
	return min(pause, backoffCap)
}

// newBatchID mints the idempotency key for one batch. Unlike a capture,
// an upload can wait: no CSPRNG means no new batch, never a weaker id.
func newBatchID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("minting a batch id: %w", err)
	}
	return "b-" + hex.EncodeToString(b[:]), nil
}
