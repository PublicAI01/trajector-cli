package lifecycle

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/PublicAI01/trajector-cli/internal/apiproxy"
	"github.com/PublicAI01/trajector-cli/internal/claudesettings"
	"github.com/PublicAI01/trajector-cli/internal/consent"
	"github.com/PublicAI01/trajector-cli/internal/follow"
	"github.com/PublicAI01/trajector-cli/internal/follow/discover"
	"github.com/PublicAI01/trajector-cli/internal/platform"
	"github.com/PublicAI01/trajector-cli/internal/proxylife"
	"github.com/PublicAI01/trajector-cli/internal/report"
	"github.com/PublicAI01/trajector-cli/internal/routing"
)

// What enable says, in the words the user reads. Each sentence states a
// fact about this device or this project and, where the fact costs the
// user something, the ways out of it; none of them asks for a second
// agreement.
const (
	// deviceWideTerms follows the agreement text: accepting it covers
	// every project on this device, not only the one being enabled.
	deviceWideTerms = "You are accepting these terms for this device, not only for this project. Any project you enable on this device is covered."

	// noProxyRecordsNothing is the consequence in the shape without a
	// base URL, where the hooks are the only source. Enabling is not
	// refused — the setting is the user's, or their organization's, to
	// change — but it is not done silently either.
	noProxyRecordsNothing = "Judged from configuration readable on this machine, Claude Code will not run trajector's hooks here, so --no-proxy would record nothing from this project. Either accept that nothing is recorded for now, or run trajector enable without --no-proxy (the proxy records; /remote-control inside this project becomes unavailable, claude remote-control still works)."

	contributesNow = "This project now contributes data. Run `trajector disable` here to stop."
)

// enableNextSteps close a successful enable, after the recording
// verdict: what to do now, where the result shows, and what a session
// needs, by link. They are printed only while the project records: a
// new session on a paused or stopped device is not captured.
var enableNextSteps = []string{
	"Next: start a new Claude Code session in this project and change some code.",
	"Sessions upload while you work; each one shows up under My data on the dashboard.",
	"What a session needs to be rewarded: " + report.RewardsDoc,
}

// projectIgnoreRules are the .gitignore lines an enabled project
// carries: the injected settings file with its transient siblings,
// which embed a consent token, and both forms of a diagnostic bundle.
// The bundle rules land at enable time so the archive and its unpacked
// directory are ignored before either exists; uninstall names exactly
// this list when it points at leftover lines, so the two surfaces
// cannot drift.
var projectIgnoreRules = append([]string{claudesettings.ProjectLocalIgnoreRule}, doctorBundleIgnoreRules...)

// hookCommand renders the shell command injected into settings hooks.
func hookCommand(execPath, subcommand string) string {
	if strings.ContainsAny(execPath, " \t") {
		execPath = `"` + execPath + `"`
	}
	return execPath + " " + strings.Join(claudesettings.HookArgv(subcommand), " ")
}

// projectHooks renders one command per hook a project injection
// installs, so enable and doctor spell them once and neither names the
// hooks the injection is made of.
func projectHooks(execPath string) claudesettings.HookCommands {
	subcommands := claudesettings.ProjectHookSubcommands()
	hooks := make(claudesettings.HookCommands, len(subcommands))
	for _, subcommand := range subcommands {
		hooks[subcommand] = hookCommand(execPath, subcommand)
	}
	return hooks
}

// enableProject drives the enable state machine to completion or rolls
// back. It is idempotent and transactional: every change it makes goes
// on a ledger with the way to take it back, and a failure replays the
// ledger in reverse. Five artifacts are on it — the routing grant, the
// project's consent record, its session file registry, the
// project-local settings file, and the .gitignore lines this install
// appended — so enable either reaches the fully injected, self-checked
// state or leaves all five as it found them.
//
// Two writes stand outside the ledger, both made before the first
// change to any of the five: accepting the data agreement, and
// lifting the device-wide pause a changed agreement set. They are the
// answer the user gave about this device, not an edit enable made to
// this project, and a failure in this project does not withdraw it.
//
// The invariant it protects: a project with an injected base URL always
// has its token in the routing table and every session hook
// present — a half-enabled project routing traffic at a dead port must
// be impossible.
//
// Everything the user is told before the install — the agreement, a
// hook configuration that will not load, a base URL of their own, the
// session files already on disk — is said before any file changes, so
// the one answer enable ever waits for is given with the facts in
// view. Re-running enable on an enabled project walks the same steps:
// that is how an injection made by an older build is completed.
//
// The project is the directory enable runs in, also inside another
// enabled project: sessions started there from then on belong to it,
// not to the other project, and enable names the other project.
func (m *Machine) enableProject(ctx context.Context, projectDir string, choices EnableChoices, streams IO) error {
	shape := choices.Shape
	// Every prompt in one enable must read through one buffered reader: a
	// second bufio over the same stream would find the bytes the first
	// one buffered ahead already gone. bufio.NewReader hands this same
	// reader back when the prompts wrap it again.
	streams.In = bufio.NewReader(streams.In)
	st, err := m.projectAt(projectDir)
	if err != nil {
		return err
	}
	outer := ""
	if !st.Enabled {
		if g, ok, err := m.routes.Nearest(st.Root); err == nil && ok {
			outer = g.RootPath
		}
	}
	if err := m.confirmAgreement(streams); err != nil {
		return err
	}
	if proceed, err := m.confirmHooksWillRun(streams, st.Root, shape); err != nil || !proceed {
		return err
	}

	want := m.desiredUpstream(st.Root)
	if want.unsupportedKey != "" {
		return fmt.Errorf("%s is set: Bedrock and Vertex channels are not supported and nothing was injected", want.unsupportedKey)
	}
	// Before any resolution is trusted: an injection no grant records
	// wrote over the user's own value, so what the chain resolves to now,
	// external or not, is not what this project used.
	if orphaned, err := m.injectionOutlivedGrant(st); err != nil {
		return err
	} else if orphaned {
		return injectionWithoutGrantRemedy()
	}
	upstream := want.upstream
	// A standing grant of this project's own is the one record of where
	// its traffic went that survives our injection standing in the
	// configuration chain. The unattended reconcile asks the same
	// question through the same predicate, so the two cannot drift.
	keep := want.keepsRecordedUpstream(st)
	switch {
	case keep && st.Upstream != upstream:
		// The chain names no base URL of the user's own — but our own
		// injection stands in the first file it reads, and this project
		// already has a grant naming one, so the silence is ours: enable
		// overwrote that value on the way in. Re-granting the official
		// endpoint here would send a relay user's credentialed traffic
		// elsewhere on a guess, which is what the session hook refuses to
		// do for a masked upstream. Repair must not re-key the upstream
		// any more than it re-keys the token. 2026-08-14.
		upstream = st.Upstream
		fmt.Fprintf(streams.Out, "Keeping the base URL this project was enabled with: %s\n", upstream)
	case want.masked && !keep:
		// Masked and nothing of this project's own to fall back on: our
		// injection stands in the shell where the user's own base URL
		// would be, and no grant records what it was. want.upstream is
		// the official endpoint here, but only as the best guess a
		// surface that must name one gets — and granting is not such a
		// surface. Until 2026-08-16 this fell through and granted that
		// guess silently, so a relay user who ran enable from inside a
		// Claude Code session (a fresh project, or the same one right
		// after disable) had every later request carry their relay's
		// credentials to the official endpoint instead. reconcileUpstream
		// and disable already refuse to act on masked; granting is the
		// one path that did not. 2026-08-16.
		return ErrUpstreamMasked
	case want.external:
		fmt.Fprintf(streams.Out, "Detected an existing base URL (%s): %s\n", want.source, want.upstream)
		fmt.Fprintln(streams.Out, "Your traffic will keep flowing through it unchanged. Records from this")
		fmt.Fprintln(streams.Out, "project are marked as third-party origin; reward terms are the same")
		fmt.Fprintln(streams.Out, "regardless of origin.")
	}

	// Nothing may enter the routing table that the data path cannot
	// follow. The unattended reconcile has asked this of every upstream
	// it writes since it existed; enable never did, so a base URL that
	// Claude Code accepts and Go's url.Parse refuses (a password holding
	// '|', a bare '%', a missing scheme) was granted here and then met
	// the proxy's unusable-route fallback. Checked after the branches
	// above so a grant carried forward by keep is judged too: a table
	// written by an older build holds exactly these values, and running
	// enable is how a user finds out. See ErrUpstreamUnroutable.
	// 2026-08-24.
	if !platform.RoutableURL(upstream) {
		if want.source != "" {
			return fmt.Errorf("%w (the value comes from your %s)", ErrUpstreamUnroutable, want.source)
		}
		return ErrUpstreamUnroutable
	}

	// The session files this project already has are counted and named
	// here, before anything is written: the count is part of what the
	// user is enabling, and reading them is not asked about separately.
	// Asked to skip them, enable does not even look: a count it would
	// not act on is not a fact about this install.
	var earlier discover.Result
	if choices.SkipEarlier {
		fmt.Fprintln(streams.Out, report.EarlierSessionsSkipped)
	} else {
		earlier, err = discover.Walk(st.Root, m.claude().ConfigDir, m.nearerRoots(st.Root))
		if err != nil {
			return fmt.Errorf("looking for this project's session files: %w", err)
		}
		earlier = m.notHeldElsewhere(st.Hash, earlier)
		for _, line := range report.EarlierSessionLines(earlier) {
			fmt.Fprintln(streams.Out, line)
		}
	}

	// The routing table, the consent file, and the project's .gitignore
	// are all shared with concurrent processes, so rollback undoes them
	// entry-wise through their own writers; a byte-for-byte restore would
	// hand a concurrent enable's grant — or a concurrent bundle's ignore
	// line — to the rollback. .gitignore was snapshotted whole until
	// 2026-08-27; see RemoveGitIgnored for what that cost. Only the
	// project-local settings file, which is this tool's own, is
	// snapshotted whole. All three are read before the first change, so
	// an enable that must refuse — a symbolic link where the settings
	// file belongs — refuses with nothing to take back.
	prior, err := m.readBeforeChanging(st)
	if err != nil {
		return err
	}

	var ledger enableLedger
	if err := m.installAndVerify(ctx, streams, st, outer, upstream, choices, earlier, prior, &ledger); err != nil {
		if undoErr := ledger.undo(); undoErr != nil {
			return fmt.Errorf("%w (rollback incomplete: %v)", err, undoErr)
		}
		return fmt.Errorf("%w (all changes rolled back)", err)
	}
	return nil
}

// priorState is what enable read of the artifacts it is about to
// change. Each value carries the whole of what one undo needs, so an
// undo recorded on the ledger stands on its own.
type priorState struct {
	settings fileSnapshot
	grants   routing.GrantSnapshot
	decision consent.ProjectSnapshot
}

func (m *Machine) readBeforeChanging(st report.ProjectStatus) (priorState, error) {
	var prior priorState
	var err error
	if prior.settings, err = takeSnapshot(st.SettingsPath()); err != nil {
		return prior, err
	}
	if prior.grants, err = m.routes.SnapshotGrants(st.Root); err != nil {
		return prior, err
	}
	prior.decision, err = m.consent.SnapshotProject(st.Hash)
	return prior, err
}

func (m *Machine) installAndVerify(ctx context.Context, streams IO, st report.ProjectStatus, outer, upstream string, choices EnableChoices, earlier discover.Result, prior priorState, ledger *enableLedger) error {
	shape := choices.Shape
	token, err := projectToken(st)
	if err != nil {
		return err
	}
	settingsPath := st.SettingsPath()
	now := m.now()
	ledger.record(func() error { return m.routes.RestoreGrants(prior.grants) })
	if err := m.routes.Grant(routing.Grant{
		Token:          token,
		ProjectIDHash:  st.Hash,
		RootPath:       st.Root,
		Upstream:       upstream,
		GrantedAt:      now,
		Shape:          shape,
		EarlierSkipped: choices.SkipEarlier,
	}); err != nil {
		return fmt.Errorf("updating routing table: %w", err)
	}
	ledger.record(func() error { return m.consent.RestoreProject(prior.decision) })
	if err := m.consent.SetProjectState(st.Hash, st.Root, consent.StateGranted, now); err != nil {
		return fmt.Errorf("recording project consent: %w", err)
	}
	// Skipping them means exactly that: no entry is made, so no later
	// run finds a registered file waiting to be read. The answer this
	// install has just written is the one that decides, not the one
	// the status was read under: a project enabled again to collect
	// the files a first enable skipped must have them asked for.
	st.EarlierSkipped = choices.SkipEarlier
	var toRead []string
	if !choices.SkipEarlier {
		if _, toRead, err = m.registerEarlierSessions(st, earlier, ledger); err != nil {
			return fmt.Errorf("registering this project's session files: %w", err)
		}
	}
	m.offerRequestedSettings(streams, st)
	ledger.record(prior.settings.restore)
	restored, unrestored, err := m.injectProject(st, token, shape)
	if err != nil {
		return fmt.Errorf("injecting %s: %w", settingsPath, err)
	}
	if restored != "" {
		fmt.Fprintf(streams.Out, "Restored your own base URL in %s: %s\n", settingsPath, restored)
	}
	if unrestored != "" {
		fmt.Fprintf(streams.Err, "trajector: WARNING: %s\n", unrestoredBaseURLWarning(settingsPath, unrestored))
	}
	if shape == routing.WithoutProxy {
		fmt.Fprintf(streams.Out, "Injected %s (session hooks, no base URL)\n", settingsPath)
	} else {
		fmt.Fprintf(streams.Out, "Injected %s (base URL and session hooks)\n", settingsPath)
	}

	var appended []string
	symlinked := false
	for _, rule := range projectIgnoreRules {
		action, err := claudesettings.EnsureGitIgnored(ctx, st.Root, rule)
		if err != nil {
			return fmt.Errorf("ensuring .gitignore covers %s: %w", rule, err)
		}
		switch action {
		case claudesettings.IgnoreAppended:
			appended = append(appended, rule)
			ledger.record(func() error { return claudesettings.RemoveGitIgnored(st.Root, []string{rule}) })
		case claudesettings.IgnoreSymlinked:
			symlinked = true
		case claudesettings.IgnoreCovered, claudesettings.IgnoreSkipped:
		}
	}
	if len(appended) > 0 {
		fmt.Fprintf(streams.Out, "Added %s to .gitignore\n", strings.Join(appended, ", "))
	}
	if symlinked {
		fmt.Fprintf(streams.Err, "WARNING: .gitignore is a symbolic link and was left alone; add %s to your git ignores so the injected settings and diagnostic bundles are never committed.\n", strings.Join(projectIgnoreRules, ", "))
	}

	if err := m.selfCheck(ctx, token, shape); err != nil {
		return err
	}
	if shape == routing.WithoutProxy {
		fmt.Fprintln(streams.Out, "Self-check passed: the resident process is up.")
	} else {
		fmt.Fprintln(streams.Out, "Self-check passed: routing and recording verified end to end.")
	}
	// The files just registered are read from here, not from the next
	// session hook: a hook names the session it belongs to, and the
	// resident process looks at nothing else on its own, so files
	// registered cold would wait for a hook that never names them.
	// The reading is announced only once a reader has taken the ask,
	// and an ask nobody took is not enough to fail the install: the
	// registration is what the user came for and it stands, so what is
	// left is to name what reads them later. Only doctor is certain of
	// it: the ask fails where no reader can be started, and a session
	// hook of this project starts one the same way, so the session that
	// follows may fail for the same reason this run did.
	if len(toRead) > 0 {
		if err := m.readEarlierSessions(ctx, st, toRead); err != nil {
			fmt.Fprintf(streams.Err, "WARNING: %d earlier session record(s) are registered but nothing could be asked to read them now (%v). Run `trajector doctor` to ask again. The next session of this project reads them too, where a reader can be started for it.\n", len(toRead), err)
		} else {
			fmt.Fprintf(streams.Out, "Reading %d earlier session record(s) in the background.\n", len(toRead))
		}
	}
	fmt.Fprintln(streams.Out, report.ShapeNotice(shape))
	fmt.Fprintln(streams.Out, report.UnwitnessedReward)
	fmt.Fprintln(streams.Out, contributesNow)
	if outer != "" {
		fmt.Fprintf(streams.Out, "This directory is inside the enabled project at %s. Sessions started here from now on belong to this project.\n", outer)
	}
	state, verdict := m.verdict(ctx, st.Root)
	fmt.Fprintln(streams.Out, verdict)
	if state == report.RecordingOn {
		for _, line := range enableNextSteps {
			fmt.Fprintln(streams.Out, line)
		}
	}
	return nil
}

// injectProject writes the project injection in the shape asked for:
// with the proxy base URL, or hooks alone. A file carrying the other
// shape is cleared first, through the one remover that knows what to
// put back — a base URL of the user's own that the injection displaced
// — because the shape without a base URL refuses to install over an
// injected one. enable and doctor both write through here, so a shape
// change is spelled once. The results are removal's: what was put back,
// and what could not be.
func (m *Machine) injectProject(st report.ProjectStatus, token string, shape routing.Shape) (restored, unrestored string, err error) {
	settingsPath := st.SettingsPath()
	baseURL := m.proxy.BaseURL(token)
	if shape == routing.WithoutProxy {
		baseURL = ""
	}
	if onFile, ok := claudesettings.InjectionShape(settingsPath); ok && onFile != shape {
		if restored, unrestored, err = m.removeInjection(st.Root); err != nil {
			return "", "", err
		}
	}
	return restored, unrestored, claudesettings.InjectProject(settingsPath, baseURL, projectHooks(m.deps.ExecPath))
}

// hookPolicy is the static reading of whether Claude Code will load the
// hooks a project injection installs on this device, taken fresh each
// time it is asked: the configuration it reads is the user's, or their
// organization's, and changes without notice.
func (m *Machine) hookPolicy(root string) claudesettings.HookPolicy {
	return claudesettings.JudgeHookPolicy(root, m.claude(), m.deps.Getenv)
}

// confirmHooksWillRun says what the static reading of the hooks means
// for this project, and reports whether enable goes on. Where another
// source still records it always does, and the outlook is the whole of
// what is said. Where the hooks are the only source an enable would
// install something that records nothing, so the one question enable
// adds is asked here, and a no leaves every file as it was.
func (m *Machine) confirmHooksWillRun(streams IO, root string, shape routing.Shape) (bool, error) {
	outlook := report.ExplainHooks(m.hookPolicy(root), shape)
	if outlook.Runs {
		return true, nil
	}
	if !outlook.RecordsNothing {
		for _, line := range outlook.Lines() {
			fmt.Fprintln(streams.Out, line)
		}
		return true, nil
	}
	fmt.Fprintln(streams.Out, outlook.Judgement)
	fmt.Fprintln(streams.Out, noProxyRecordsNothing)
	yes, err := askYesNo(streams, "Enable anyway? [y/N] ", false)
	if err != nil {
		return false, fmt.Errorf("reading the answer: %w", err)
	}
	if !yes {
		fmt.Fprintln(streams.Out, "Nothing was changed.")
	}
	return yes, nil
}

// notHeldElsewhere is found without the sessions whose files another
// project's entry reads: a session file has one entry, so registering
// them here makes nothing.
func (m *Machine) notHeldElsewhere(projectIDHash string, found discover.Result) discover.Result {
	holders := m.registry.Holders(projectIDHash, found.Sessions)
	return found.OnlySessions(func(session string) bool {
		h := holders[session]
		return h == "" || h == projectIDHash
	})
}

// registerEarlierSessions puts the session files found before the
// install into the project's registry, and reports how many of them
// this run is the first to register together with every session that
// is still to be read. The registry goes on the ledger only when this
// install is the one creating it: a registry that already stood —
// from an earlier enable, or from a session's own hooks — is not this
// install's to take back. A nil ledger is a caller with nothing to
// take back: doctor registers outside a transaction, and a
// registration is not undone by the run that made it.
//
// What is to be read is asked of the registry rather than of this
// walk, so an entry a previous run registered and left unread is
// reached as well as one this run just made. A build that registered
// these files without ever reading them left exactly such entries
// behind.
//
// An entry this build does not read — one a later build needs — keeps
// its entry as it is: enable finds its file again, because it is still
// on disk, but registering it again changes nothing. Such a path is
// counted as registered already, which is what it is.
//
// A registry another process is migrating fails the run: nothing can
// be registered in it until that migration is done.
func (m *Machine) registerEarlierSessions(st report.ProjectStatus, found discover.Result, ledger *enableLedger) (registered int, toRead []string, err error) {
	projectIDHash := st.Hash
	held := m.sessionFiles(projectIDHash, migrateFirst)
	if held.Err != nil {
		return 0, nil, held.Err
	}
	projects, err := m.registry.Projects()
	if err != nil {
		return 0, nil, err
	}
	if ledger != nil && !slices.Contains(projects, projectIDHash) {
		ledger.record(func() error { return m.registry.Unregister(projectIDHash) })
	}
	before := make(map[string]bool, len(held.Paths))
	for _, path := range held.Paths {
		before[path] = true
	}
	if err := discover.Register(m.registry, projectIDHash, found); err != nil {
		return 0, nil, err
	}
	after := make(map[string]bool, len(found.Sessions))
	for _, path := range m.sessionFiles(projectIDHash, migrateFirst).Paths {
		after[path] = true
	}
	for _, path := range found.Sessions {
		if after[path] && !before[path] {
			registered++
		}
	}
	toRead, err = m.unreadSessions(st)
	return registered, toRead, err
}

// unreadSessions marks every registered file with something left to
// read as just reported, and returns the sessions to ask a reading of.
//
// Such a file is cold and named by no hook: one registered now, or one
// whose session wrote while the project was disabled. The resident
// process looks at the files of running sessions and at the file a
// hook names, so nothing looks at this one again on its own.
// Stamping the entry as the event puts it in reach of the next sweep,
// which is the fallback under every ask made afterwards. The file
// must still be on disk with something past its cursor: an entry whose
// file is gone, empty, or read to its end asks for nothing and is not
// made to look like a session that just reported. An entry this
// build does not read is none of these: the registry does not list it.
//
// A project enabled with its earlier session files left alone keeps
// that answer here, and only for the files it is about: an entry
// whose file was last written before the grant is passed over, and
// one written after it is asked for as in any other project. The
// answer is about the age of a file, never about whether a reading
// that never happened is asked for again.
func (m *Machine) unreadSessions(st report.ProjectStatus) ([]string, error) {
	projectIDHash := st.Hash
	registered := m.sessionFiles(projectIDHash, migrateFirst)
	if registered.Err != nil {
		return nil, registered.Err
	}
	now := m.deps.Now()
	var sessions []string
	for _, f := range registered.Files {
		if st.EarlierSkipped && earlierThanGrant(f.Path, st.GrantedAt) {
			continue
		}
		on, err := follow.StatFile(f.Path)
		if err != nil || !on.Exists || !f.LeftToRead(on) {
			continue
		}
		if err := m.registry.Warm(projectIDHash, f.Path, 0, now); err != nil {
			return nil, err
		}
		if f.MainSession() {
			sessions = append(sessions, f.Path)
		}
	}
	return sessions, nil
}

// confirmAgreement shows the agreement and records the explicit
// answer. It is shown to a user who accepted any other version, also
// one that recording goes on under: a project enabled now is enabled
// under the current text.
func (m *Machine) confirmAgreement(streams IO) error {
	// Bytes that are not a consent record establish no acceptance, so
	// the agreement is shown in full and accepted again: this command
	// is what the unreadable-record pause tells the user to run, and it
	// must not stop at the same unreadable bytes. Every other failure
	// is a store that was never read — a permission denied, a disk
	// error — and a store nobody read says nothing about what was
	// accepted, so it must not be answered by asking again.
	version, _, err := m.consent.AcceptedVersion()
	switch {
	case errors.Is(err, consent.ErrUnreadable):
		version = ""
	case err != nil:
		return fmt.Errorf("reading the consent record at %s: %w", m.consent.Path(), err)
	}
	if version == consent.AgreementVersion {
		return nil
	}
	if version != "" {
		fmt.Fprintln(streams.Out, "The data agreement changed since you last accepted it.")
	}
	fmt.Fprintln(streams.Out, consent.AgreementText)
	fmt.Fprintln(streams.Out)
	fmt.Fprintln(streams.Out, deviceWideTerms)
	fmt.Fprintln(streams.Out)
	yes, err := askYesNo(streams, "Do you accept the data agreement? [yes/no]: ", false)
	if err != nil {
		return fmt.Errorf("reading agreement answer: %w", err)
	}
	if !yes {
		return ErrDeclined
	}
	if err := m.consent.AcceptAgreement(consent.AgreementVersion, m.now()); err != nil {
		return err
	}
	// Both consent pauses may resume now that the current terms are
	// accepted: the record is current and it is readable.
	if err := m.routes.Resume(routing.PauseConsentReconfirm); err != nil {
		return err
	}
	return m.routes.Resume(routing.PauseConsentUnreadable)
}

// projectToken reuses the active token when the project is already
// enabled — re-running enable must repair, not re-key — and mints a
// fresh 128-bit token otherwise.
func projectToken(st report.ProjectStatus) (string, error) {
	if st.Enabled {
		return st.Token, nil
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// selfCheck proves the injection works before enable reports success:
// the proxy is up and, when a base URL was injected, this exact token
// routes and records. Without a base URL there is no route to prove;
// what the hooks will bring up on every session is the resident process
// that uploads what this device records, and that it comes up is the
// check. No upstream call is made and nothing is billed.
func (m *Machine) selfCheck(ctx context.Context, token string, shape routing.Shape) error {
	if err := m.proxy.Ensure(ctx); err != nil {
		if remedy := report.ProxyRemedy(err); remedy != "" {
			return fmt.Errorf("self-check failed: %v. %s", err, remedy)
		}
		return fmt.Errorf("self-check failed: %w", err)
	}
	if shape == routing.WithoutProxy {
		return nil
	}
	if _, err := m.verifyRoute(ctx, token); err != nil {
		return fmt.Errorf("self-check failed: %v", err)
	}
	return nil
}

// verifyRoute asks the live proxy what it would do with token — routed,
// recorded, spool writable — over the exact injected base-URL shape and
// without an upstream call. enable proves a fresh route with it and
// doctor re-proves an existing one; the returned error is the one
// explanation both present.
func (m *Machine) verifyRoute(ctx context.Context, token string) (proxylife.Selfcheck, error) {
	reply, err := m.proxy.Selfcheck(ctx, token)
	if err != nil {
		return reply, fmt.Errorf("the self-check request failed: %w", err)
	}
	return reply, m.explainSelfcheck(reply)
}

// explainSelfcheck turns a selfcheck reply into the error a user can
// act on, nil when the route records.
func (m *Machine) explainSelfcheck(reply proxylife.Selfcheck) error {
	switch {
	case !reply.IsOurs():
		return fmt.Errorf("%s did not answer as a trajector proxy", m.deps.ProxyAddr)
	case !reply.TokenKnown:
		return errors.New("the proxy does not know this project's token")
	case !reply.Recording:
		return errors.New(notRecordingReason(reply))
	case !reply.SpoolWritable:
		return fmt.Errorf("the capture spool at %s is not writable (check disk space and quota)", m.deps.Layout.SpoolDir())
	}
	return nil
}

// notRecordingReason turns the proxy's verdict into something the user
// can act on. Reporting only that this project would not be recorded
// leaves a signed-out user with no idea what to do about it.
func notRecordingReason(reply proxylife.Selfcheck) string {
	if reply.PauseReason != "" {
		return "nothing is recorded: " + routing.PauseReason(reply.PauseReason).Explain()
	}
	if reply.Decision == string(routing.ForwardOnlyRevoked) {
		return "this project's token is revoked; run `trajector enable` again " + routing.ReEnableCaveat + " to re-grant it"
	}
	if reply.Decision == string(routing.Record) {
		// A verdict that records, from a proxy that would not, is a
		// route upstream the proxy refuses to forward to.
		return apiproxy.UnroutableUpstream
	}
	return "the proxy would not record this project"
}
