package report

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/apiproxy"
	"github.com/PublicAI01/trajector-cli/internal/platform"
	"github.com/PublicAI01/trajector-cli/internal/proxylife"
	"github.com/PublicAI01/trajector-cli/internal/routing"
	"github.com/PublicAI01/trajector-cli/internal/tokenstore"
	"github.com/PublicAI01/trajector-cli/internal/upload"
)

// Findings accumulates what a doctor run establishes, in the lines
// every surface states its facts in. What a Diagnosis alone answers is
// written by this package; what a repair did is the machine's own
// sentence, said by nothing else, and the machine writes it here so
// that one run reads as one report whichever half produced a line.
type Findings struct {
	lines
}

// OKf records a check that passed.
func (f *Findings) OKf(format string, a ...any) { f.addf(severityOK, format, a...) }

// Fixedf records a repair this run already made.
func (f *Findings) Fixedf(format string, a ...any) { f.addf(severityFixed, format, a...) }

// Problemf records something the user still has to act on, where no one
// command resolves it. A problem that has one is stated by ProblemFix
// instead, so that the command is never buried in the sentence.
func (f *Findings) Problemf(format string, a ...any) { f.addf(severityError, format, a...) }

// ProblemFix records something the user has to act on, split into the
// three things they need: what is wrong, why it is wrong, and the one
// command that ends it. The fix carries the command and nothing else —
// no explanation belongs on a line meant to be copied — and the
// headline carries no command, so the two never state it twice.
func (f *Findings) ProblemFix(headline, why, fix string) { f.problemFix(headline, why, fix) }

// warnf records something to watch that no one command ends. It never
// counts toward the exit code: a state this device cannot explain is
// not a state it can call broken.
func (f *Findings) warnf(format string, a ...any) { f.addf(severityWarning, format, a...) }

// notef records something the user should read that doctor can neither
// verify nor fix, so it never counts toward the exit code. Every notef a
// run prints comes from a diagnosis rather than from a repair, which is
// why it is this package's to write and not the machine's.
func (f *Findings) notef(format string, a ...any) { f.addf(severityNote, format, a...) }

// Detailf attaches a follow-up line to the most recent finding.
func (f *Findings) Detailf(format string, a ...any) { f.detailf(format, a...) }

// Problems counts the findings the user still must act on.
func (f *Findings) Problems() int { return f.count(severityError) }

// Render writes every finding in the order it was established. doctor
// marks every line it prints, including the ones that passed: a run
// that repairs nothing still has to show that each check was made.
func (f *Findings) Render(out io.Writer, style Style) {
	render(out, style, f.all, layout{markEvery: true})
}

// DoctorDevice reports the device-wide facts a doctor run opens with:
// whether the pairing state could be read at all, whether the routing
// table could, whether a device-wide pause stands, and how trajector
// keeps itself up to date.
func DoctorDevice(f *Findings, d Diagnosis) {
	doctorTokenStore(f, d.TokenStore)
	doctorTable(f, d.Project)
	doctorPause(f, d.Project)
	doctorAutoUpgrades(f, d.AutoUpgrades)
}

// DoctorStaleDiscoveryHook states what a doctor run did about a hook
// trajector left where Claude Code does not read it. It is written
// only for a diagnosis that found one, and err is what removing it
// returned: nil means the file no longer carries it.
func DoctorStaleDiscoveryHook(f *Findings, err error) {
	if err != nil {
		f.Problemf("%s, and it could not be removed: %v", staleDiscoveryHookFact, err)
		f.Detailf("%s", staleDiscoveryHookWhy)
		return
	}
	f.Fixedf("%s", staleDiscoveryHookRemoved)
}

// DoctorData reports the captured data on this machine: the spool that
// holds it, the quarantine it may be waiting in, every reason it is not
// moving, and anything else the service last said.
func DoctorData(f *Findings, d Diagnosis) {
	doctorSpool(f, d)
	doctorRejected(f, d)
	doctorStandings(f, d.Standings, d.Uploads)
	doctorService(f, d.Handshake)
}

// doctorTokenStore distinguishes signed-out from cannot-read: an
// unreadable token store leaves the pairing state unknown, and unknown
// must never present as the signed-out state.
func doctorTokenStore(f *Findings, ts TokenStoreState) {
	if ts.Err == nil {
		return
	}
	f.ProblemFix(tokenStoreUnreadableHeadline, tokenStoreUnreadableWhy(ts.Err), tokenStoreUnreadableFix)
	f.Detailf("Set the backend that way only where the OS keyring is unavailable on this device.")
}

// The three parts of an unreadable token store. The distinction the why
// carries is the whole point of the finding: an unreadable store leaves
// the pairing state unknown, and unknown must never present as the
// signed-out state.
const (
	tokenStoreUnreadableHeadline = "the device token store could not be read"
	tokenStoreUnreadableFix      = tokenstore.BackendEnv + "=file " + fixLogin
)

func tokenStoreUnreadableWhy(err error) string {
	return fmt.Sprintf("%v, so the pairing state is unknown, which is not the signed-out state", err)
}

// doctorPause reports a device-wide pause, stored or about to be set
// (ProjectStatus.Pause). Doctor never lifts one —
// signing in and reconfirming the agreement are the user's decisions —
// so this is always a problem with the lifting command named.
func doctorPause(f *Findings, st ProjectStatus) {
	pause := st.Pause()
	if pause == "" {
		return
	}
	why, fix := pauseWhyFixFor(st)
	f.ProblemFix(strings.ToLower(pausedEverywhere), why, fix)
	for _, next := range pauseNextSteps(pause) {
		f.Detailf("%s", next)
	}
}

// DoctorSelfcheckPaused states a project's self-check that the live
// proxy answered with the device-wide pause doctorPause reported for the
// same run: the project is routed, and what the pause stops, why it
// stands and what lifts it are said once, there. reported is that pause,
// empty when doctorPause reported none. It writes nothing and reports
// false for any other pause, which the caller explains in full. It is a
// note, not a problem: the pause is counted once, where it is reported.
func DoctorSelfcheckPaused(f *Findings, reported, proxyPause routing.PauseReason) bool {
	if proxyPause == "" || proxyPause != reported {
		return false
	}
	f.notef("live proxy routes this project; %s (see above)", strings.ToLower(pausedEverywhere))
	return true
}

// DoctorProject reports what a diagnosis establishes about the current
// project, and the next step where there is one: an arrangement across
// a WSL boundary that records nothing, the static reading of whether
// the hooks load, sessions the hooks never reported, and the
// directories the search could not cover. It says nothing about Remote
// Control: that is a choice made at enable time and shown by status,
// not a fault.
func DoctorProject(f *Findings, d Diagnosis) {
	st := d.Project
	if !st.Enabled {
		return
	}
	if st.WindowsSideClaude {
		f.Problemf("%s", windowsSideClaudeFact)
		f.Detailf("%s", windowsSideClaudeWhy)
		f.Detailf("%s", windowsSideWayOut)
	}
	doctorHookPolicy(f, d)
	doctorSessionFiles(f, d)
}

// doctorHookPolicy states the static reading of whether the hooks
// load and, when they will not, what to change. It is never a
// problem: the setting is the user's or their organization's to
// keep, and a doctor run on a device that keeps it must still pass.
func doctorHookPolicy(f *Findings, d Diagnosis) {
	if d.HookPolicy == nil {
		return
	}
	outlook := ExplainHooks(*d.HookPolicy, d.Project.Shape)
	if outlook.Runs {
		f.OKf("%s", outlook.Judgement)
		return
	}
	f.notef("%s", outlook.Judgement)
	f.Detailf("Change that setting where it is set, or ask whoever manages it to.")
	f.Detailf("%s", outlook.follows())
}

// doctorSessionFiles reports the second reading of the project's
// session files. The sessions it found that the registry does not
// hold are split by when they were written, because the two halves
// are different facts: one written before the project was enabled
// went through no hook because there was none, and one written after
// it went past a hook that reported nothing. Only the second is a
// fault, and its cause is not this device's to name — several
// unreadable ones produce it, so it is stated as what it is, a state
// this device cannot explain. A registry that refuses a new entry
// explains both halves, and is said in their place. Everything the
// reading could not cover
// is stated as it is, never counted as a fault. A diagnosis that took
// no second reading says nothing here: the registry's own account is
// status's to print, not a finding.
func doctorSessionFiles(f *Findings, d Diagnosis) {
	s := d.SessionFiles
	if s.Err != nil {
		f.Problemf("the session file registry could not be read: %v", s.Err)
		return
	}
	if s.UnreadableEntries > 0 {
		f.warnf("%s", unreadableEntriesLine(s.UnreadableEntries))
	}
	if s.WalkErr != nil {
		f.Problemf("could not look for this project's session files: %v", s.WalkErr)
		return
	}
	if !s.Walked {
		return
	}
	switch {
	case s.Unregistered == 0:
		f.OKf("every session file of this project is registered (%d session(s))", s.Sessions)
	case s.NewEntryRefused != nil:
		// Every registration fails, so the sessions found unregistered
		// need no other explanation, and neither way of registering them
		// the lines below would name works.
		f.Problemf("%s: %v", newEntryRefusedHeadline, s.NewEntryRefused)
	case d.HookPolicy != nil && !d.HookPolicy.Runs:
		doctorEarlierSessions(f, d)
		if s.unreported() > 0 {
			f.notef("%d session(s) of this project were written without a hook of trajector's reporting them, which follows from the setting above", s.unreported())
		}
	default:
		doctorEarlierSessions(f, d)
		if s.unreported() > 0 {
			f.warnf("%s", unreportedSessionsHeadline(s.unreported()))
			for _, cause := range unreportedSessionCauses {
				f.Detailf("%s", cause)
			}
		}
	}
	for _, line := range gapLines(s.Gaps) {
		f.notef("%s", line)
	}
}

// doctorEarlierSessions states the half of the unregistered sessions
// that predate the grant, with the one way they are registered. It
// runs under every reading of the hooks, because the setting that
// keeps the hooks from loading explains nothing about a file written
// before there was a hook at all. A project enabled with its earlier
// sessions skipped has them on disk unregistered by the user's own
// choice; status says so and doctor has nothing to report about them.
func doctorEarlierSessions(f *Findings, d Diagnosis) {
	if d.SessionFiles.Earlier == 0 || d.Project.EarlierSkipped {
		return
	}
	f.notef("%s", earlierSessionsHeadline(d.SessionFiles.Earlier))
	f.Detailf("%s", earlierSessionsFix)
}

// doctorSpool verifies the capture spool accepts writes within quota,
// and states the rawcalls a full spool or a full disk has cost so far.
func doctorSpool(f *Findings, d Diagnosis) {
	s := d.Spool
	if s.OpenErr != nil {
		f.Problemf("%s", spoolUnusableHeadline(s))
		return
	}
	if s.WritableErr != nil && s.full() {
		// The problem carries what the full spool refused as its details.
		f.take(spoolFullProblem(d))
		f.Detailf("Spool: %s of %s used at %s.", platform.HumanBytes(s.Usage), platform.HumanBytes(s.Quota), s.Dir)
		return
	}
	if s.WritableErr != nil {
		f.Problemf("%s", spoolUnwritableHeadline(s.WritableErr))
		f.Detailf("Spool: %s of %s used at %s.", platform.HumanBytes(s.Usage), platform.HumanBytes(s.Quota), s.Dir)
	} else {
		f.OKf("capture spool writable (%s of %s used)", platform.HumanBytes(s.Usage), platform.HumanBytes(s.Quota))
		if s.Held.Records > 0 {
			f.notef("%s", heldHeadline(s.Held))
		}
	}
	for _, sentence := range droppedSentences(d.Dropped) {
		f.notef("%s", sentence)
	}
}

// heldHeadline is the one sentence both status and doctor use for the
// records kept on this machine, so the two surfaces cannot drift
// apart. The size is stated with the count because held records sit on
// the user's disk without counting toward the spool quota, and a count
// alone does not say how much that is.
func heldHeadline(h HeldRecords) string {
	return fmt.Sprintf("%d segment(s) from %d session(s) (%s) are held on this machine because their shape is new to this build; they are not uploaded",
		h.Records, h.Sessions, platform.HumanBytes(h.Bytes))
}

// doctorRejected surfaces quarantined batches. They are never deleted
// or retried automatically — what happens to them is the user's call —
// so doctor lists each with its recorded reason and the commands that
// end its wait. The two causes part ways on the remedy: a batch the
// service refused can be requeued, while records this machine set aside
// as unreadable can never re-enter the spool, so offering requeue for
// them would send the user to a command that refuses.
func doctorRejected(f *Findings, d Diagnosis) {
	if d.RejectedErr != nil {
		f.Problemf("%s", rejectedUnreadableHeadline(d))
		return
	}
	if len(d.Rejected) == 0 {
		f.OKf("no rejected batches quarantined")
		return
	}
	f.ProblemFix(quarantineHeadline(d.Rejected), quarantineWhy, quarantineFix)
	f.Detailf("%s", quarantineAllNote)
	intact, unreadable := false, false
	for _, b := range d.Rejected {
		line := fmt.Sprintf("%s: %d record(s)", b.BatchID, b.Records)
		when := ""
		if !b.Reason.At.IsZero() {
			when = " " + b.Reason.At.UTC().Format(time.RFC3339)
		}
		switch b.Reason.Cause {
		case upload.CauseUnreadable:
			unreadable = true
			line += ", set aside" + when + " — never sent: unreadable in the spool"
		case upload.CauseTooLarge:
			intact = true
			line += ", set aside" + when + " — too large to send as one batch"
		default:
			intact = true
			if when != "" {
				line += ", rejected" + when
			}
		}
		if b.Reason.Details != "" {
			line += " (" + b.Reason.Details + ")"
		}
		f.Detailf("%s", line)
	}
	if intact {
		f.Detailf("Requeue uploads them again; `trajector doctor discard <batch-id>` (or `--all`) deletes them for good.")
	}
	if unreadable {
		f.Detailf("Unreadable records cannot be requeued; `trajector doctor discard <batch-id>` deletes them for good.")
	}
}

// doctorStandings explains every reason uploads are held back, each in
// the same shape: the standing's own sentence, then the service's words
// if it supplied any, then the standing's own remedy. Reading three
// gates that stopped uploads for three different reasons therefore
// takes learning one shape, and none of the wording is doctor's to
// choose. What the last attempt failed with follows them, in the
// words status uses.
//
// None of them is a problem. Being behind the service's minimum, or
// waiting out a pause, or holding an account whose data authorization
// is unfinished, is not a broken machine: nothing doctor can do would
// change any of it, and counting them would fail `trajector doctor` on
// a healthy install over states the user resolves elsewhere.
func doctorStandings(f *Findings, standings []upload.Standing, uploads upload.State) {
	for _, s := range standings {
		f.notef("%s", doctorClause(s.Explain()))
		if s.Message != "" {
			f.Detailf("%s", ServiceWords(s.Message))
		}
		if remedy := s.Remedy(); remedy != "" {
			f.Detailf("%s", remedy)
		}
		if s.Reason == upload.AuthorizationGate {
			// The one gate a user is likeliest to read as data loss: the
			// service refused the account, not the batch.
			f.Detailf("Captured data is kept; nothing was quarantined.")
		}
	}
	if uploads.LastError != "" {
		f.notef("%s", doctorClause(lastErrorLine(uploads)))
	}
}

// lastErrorLine is the one sentence both status and doctor use for what
// the last upload attempt failed with, so the two surfaces cannot drift
// apart.
func lastErrorLine(u upload.State) string {
	return fmt.Sprintf("Last error: %s (%s).", u.LastError, u.LastErrorAt.UTC().Format(time.RFC3339))
}

// doctorService relays what the service last said about anything other
// than uploading, which is the notice and nothing else — every reason
// it gave for not uploading is a standing.
func doctorService(f *Findings, h platform.Handshake) {
	if h.Notice != "" {
		f.notef("notice from the service: %s", h.Notice)
	}
}

// quarantineHeadline is the one sentence both status and doctor use for
// quarantined batches, so the two surfaces cannot drift apart.
func quarantineHeadline(rejected []upload.RejectedBatch) string {
	records := 0
	for _, b := range rejected {
		records += b.Records
	}
	return fmt.Sprintf("%d record(s) in %d rejected batch(es) are quarantined and will not be retried automatically", records, len(rejected))
}

// spoolUnusableHeadline is the one sentence both status and doctor use
// for a spool that could not be opened or read, so the two surfaces
// cannot drift apart.
func spoolUnusableHeadline(s SpoolState) string {
	return fmt.Sprintf("the capture spool at %s is not usable: %v", s.Dir, s.OpenErr)
}

// spoolUnwritableHeadline is the one sentence both status and doctor use
// for a spool that opened but refuses writes. Every such refusal stops
// recording, whatever caused it, so both surfaces say so and name the
// cause the spool itself reported.
func spoolUnwritableHeadline(err error) string {
	return fmt.Sprintf("the capture spool is not writable, so recording is stopped: %v", err)
}

// The one writability refusal that has a way out of its own, in the
// three parts every surface states it in: what is wrong, why nothing
// records, and the one command that frees it. Both surfaces read these
// through spoolFullProblem, so the two cannot drift apart.
const (
	spoolFullHeadline = "recording is stopped: the capture spool is full"
	spoolFullWhy      = "captured data fills the spool to its quota, so nothing more can be written"
	spoolFullFix      = "trajector upload --force"
	// spoolFullOutpacedWhy replaces the why, and the fix, where uploads
	// are already running: the command that frees the spool is at work,
	// and naming it would send the user to run what is running.
	spoolFullOutpacedWhy = "captures arrive faster than this device uploads them, so the spool stays at its quota while uploads run"
)

// fixLogin is the command that pairs this device, the one way uploads
// start on a device that is not signed in.
const fixLogin = "trajector login"

// uploadsRunning reports a device that is signed in and whose own proxy
// holds the port with nothing holding its uploads back: what the spool
// holds is leaving as fast as this device sends it.
func uploadsRunning(d Diagnosis) bool {
	return d.TokenStore.Paired && d.TokenStore.Err == nil &&
		d.Proxy.Holder == proxylife.HolderOurs && len(d.Standings) == 0
}

// spoolFullProblem is the one problem both status and doctor state for
// a full spool. Its remedy follows from why the spool stays full: a
// device that is not signed in uploads nothing until it is, and its
// remedy is the one that makes it signed in; uploads held back, or no
// proxy to run them, leave a forced upload as the command that frees
// it; uploads already running leave none. Under each, what the full
// spool has refused so far is counted.
func spoolFullProblem(d Diagnosis) line {
	one := line{severity: severityError, text: spoolFullHeadline, why: spoolFullWhy, fix: spoolFullFix}
	switch {
	case d.TokenStore.Err != nil:
		one.fix = tokenStoreUnreadableFix
	case !d.TokenStore.Paired:
		one.fix = fixLogin
	case uploadsRunning(d):
		one.why, one.fix = spoolFullOutpacedWhy, ""
	}
	one.details = droppedSentences(d.Dropped)
	return one
}

// droppedSentences is what every surface says about the rawcalls that
// were not recorded for a cause the user can act on — a full spool, a
// full disk: since when, how many, and how recently. It says nothing
// where none was refused, and says so where the account could not be
// read, which must not present as none.
func droppedSentences(d DroppedState) []string {
	var out []string
	if d.Err != nil {
		out = append(out, fmt.Sprintf("The record of dropped captures could not be read: %v.", d.Err))
	}
	for _, refused := range []struct {
		apiproxy.DroppedReason
		because string
	}{
		{d.SpoolFull(), "the spool was full"},
		{d.DiskFull(), "the disk that holds the spool had no space left"},
	} {
		if refused.Count == 0 {
			continue
		}
		out = append(out, fmt.Sprintf("Since %s, %d rawcall(s) (%s) were not recorded because %s; the last at %s.",
			refused.FirstAt.UTC().Format(time.RFC3339), refused.Count, platform.HumanBytes(refused.Bytes),
			refused.because, refused.LastAt.UTC().Format(time.RFC3339)))
	}
	return out
}

// The three parts of what a quarantined batch asks of the user. The
// headline counts them and is written beside this; the fix names the
// command that ends the wait, and the other exit is stated under it,
// because choosing between them is the whole question. What takes every
// batch at once is stated below the fix rather than on it: that line is
// copied whole, so it holds a command and nothing else.
const (
	quarantineWhy     = "the service refused them, or this machine could not read them or found a batch too large to send, and none is retried on its own"
	quarantineFix     = fixDoctor + " requeue <batch-id>"
	quarantineAllNote = "Name --all in place of a batch id to take every quarantined batch at once."
)

// rejectedUnreadableHeadline is the one sentence both status and doctor
// use for a quarantine directory that could not be read.
func rejectedUnreadableHeadline(d Diagnosis) string {
	return fmt.Sprintf("the rejected batches at %s could not be read: %v", d.RejectedDir, d.RejectedErr)
}

// DoctorEnvironment points out platform topologies that need care.
// These are informational: there is no reliable signal to check against,
// so nothing here counts as a problem.
func DoctorEnvironment(f *Findings) {
	if runtime.GOOS == "linux" && isWSL() {
		f.OKf("running under WSL: Claude Code must also run inside WSL; a Windows-native claude cannot reach this trajector")
	}
	if runtime.GOOS == "windows" {
		f.OKf("Windows: if a firewall prompt appears for the proxy, allow loopback access; the proxy only ever binds 127.0.0.1")
	}
}

// isWSL detects Windows Subsystem for Linux by its kernel signature.
func isWSL() bool {
	data, err := os.ReadFile("/proc/version")
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(string(data)), "microsoft")
}

// DoctorDeviceHeading heads the device's part of a doctor run that
// covers every project; each project's part is headed by its root.
const DoctorDeviceHeading = "Device"

// RenderSection writes heading and the findings under it, set off by a
// blank line: the shape of each part of a doctor run that covers every
// project.
func (f *Findings) RenderSection(out io.Writer, style Style, heading string) {
	fmt.Fprintf(out, "\n%s\n", heading)
	f.Render(out, style)
}

// DoctorProjectGone states that a project's root is no longer there. It
// is not a problem: the grant stands, nothing there can be checked or
// repaired, and the user may have moved or deleted the directory on
// purpose.
func DoctorProjectGone(f *Findings) {
	f.notef("this directory is not there any more, so it was skipped")
}

// DoctorProjectFailed states that a project's part of a doctor run
// stopped at err, so that one project that cannot be checked does not
// keep the rest of the run from checking the others.
func DoctorProjectFailed(f *Findings, err error) {
	f.Problemf("this project could not be checked: %v", err)
}
