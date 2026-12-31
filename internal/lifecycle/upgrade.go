package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"slices"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/consent"
	"github.com/PublicAI01/trajector-cli/internal/follow"
	"github.com/PublicAI01/trajector-cli/internal/proxylife"
	"github.com/PublicAI01/trajector-cli/internal/proxyserve"
	"github.com/PublicAI01/trajector-cli/internal/routing"
	"github.com/PublicAI01/trajector-cli/internal/selfupdate"
	"github.com/PublicAI01/trajector-cli/internal/tokenstore"
	"github.com/PublicAI01/trajector-cli/internal/userdirs"
)

// managerHandback is how to move an installation its package manager
// owns: the manager's name as the user knows it, and the command that
// does the upgrade. One entry per manager selfupdate can recognize.
var managerHandback = map[selfupdate.Manager]struct{ name, command string }{
	selfupdate.Homebrew: {"Homebrew", "brew upgrade trajector"},
	selfupdate.Scoop:    {"Scoop", "scoop update trajector"},
}

// upgradeLockWait is how long a manual upgrade waits for one already
// running on this machine — the background checker, or another
// terminal — before saying so. The one running takes minutes when it
// downloads, so waiting it out would look like a hang.
const upgradeLockWait = 2 * time.Second

// installation is this machine's trajector as selfupdate sees it.
func (m *Machine) installation() selfupdate.Installation {
	return selfupdate.Installation{
		ExecPath: m.deps.ExecPath,
		Version:  m.deps.Version,
		State:    m.deps.Layout.UpgradeState(),
		Lock:     m.deps.Layout.UpgradeLock(),
	}
}

// Upgrade replaces this binary with the newest published release and
// says which of the four things happened to it.
//
// Which release that is comes from the release source alone: the
// service's minimum client version decides whether a machine must
// upgrade, never what it upgrades to. Every exit that does not replace
// the binary leaves it exactly as it was — an upgrade that cannot
// happen must never cost the user a working trajector.
func (m *Machine) Upgrade(ctx context.Context, streams IO) error {
	out, err := selfupdate.Upgrade(ctx, m.installation(), m.deps.Releases, upgradeLockWait)
	if errors.Is(err, selfupdate.ErrBusy) {
		return errors.New("another upgrade is running on this machine; try again in a minute")
	}
	if unusable, ok := errors.AsType[*selfupdate.UnusableError](err); ok {
		fmt.Fprintln(streams.Out, doesNotStart(unusable.Version, m.deps.Version))
		return fmt.Errorf("version %s was not installed: %s", unusable.Version, unusable.Reason)
	}
	if err != nil {
		return err
	}
	switch out.Kind {
	case selfupdate.Managed:
		hand := managerHandback[out.Manager]
		fmt.Fprintf(streams.Out, "This trajector was installed with %s, which owns the binary.\n", hand.name)
		fmt.Fprintf(streams.Out, "Run `%s` instead.\n", hand.command)
	case selfupdate.NotARelease:
		fmt.Fprintf(streams.Out, "This build reports version %s, which is not a published release.\n", out.From)
		fmt.Fprintln(streams.Out, "Nothing was changed.")
	case selfupdate.AlreadyNewest:
		fmt.Fprintf(streams.Out, "trajector %s is already the newest release.\n", out.From)
		m.sayChecksOnItsOwn(streams, m.deps.ReleaseBuild)
	case selfupdate.Upgraded:
		fmt.Fprintf(streams.Out, "Upgraded trajector %s -> %s.\n", out.From, out.To)
		// The proxy this build started keeps serving until something
		// replaces it; the takeover rule then prefers the newer release.
		fmt.Fprintln(streams.Out, "A proxy from the previous build may still be running; the next session replaces it.")
		said := m.sayPauseStands(streams)
		// What is in place now came from the release index, so it is a
		// release build whatever this one is.
		m.sayChecksOnItsOwn(streams, true)
		// The build just installed has left its lines for the next
		// command; this one is that command, and the user is here. What
		// it already said above is not said twice: that it upgraded,
		// which the new build words as having happened in the
		// background, and the step a pause still asks for.
		m.tellNotices(streams, upgradedNotice(out.To), said)
	default:
		// Every outcome owes the user a sentence. An outcome no case
		// above answers is a gap in this switch, and saying nothing at
		// all would hide it behind a successful command.
		return fmt.Errorf("upgrade finished in a state this build cannot describe (%d)", out.Kind)
	}
	return nil
}

// sayPauseStands names what a pause that survived this upgrade still
// asks of the user. Which pauses those are, and what each of them then
// owes, is the pause reason's own answer: a newer build resumes nothing
// by itself. The pause is read here, never lifted. A routing table this
// build cannot read leaves the line out: the upgrade is already done,
// and a failure to add a hint to it must not report the upgrade as
// failed. It returns the line it said, empty when it said none.
func (m *Machine) sayPauseStands(streams IO) string {
	paused, err := m.routes.PausedReason()
	if err != nil {
		return ""
	}
	next := paused.ExplainAfterUpgrade()
	if next != "" {
		fmt.Fprintln(streams.Out, next)
	}
	return next
}

// checksOnItsOwn is how a manual upgrade tells the user that it is not
// the only way this device asks for a newer release, and how to stop
// the other one. The rest of what the check sends is in PRIVACY.md.
const checksOnItsOwn = `trajector also checks for a newer release once a day on its own; set "auto_upgrade": false in config.json to stop that.`

// sayChecksOnItsOwn ends a manual upgrade that left a published release
// in place with checksOnItsOwn, when that build checks on its own: by
// the same gates the session hook starts the check behind, except that
// releaseBuild says whether the build left in place is a release build.
// A build from source never checks, and neither does a device whose
// accepted agreement does not tell the user about the check, so the
// line would not be true of either. The gate on the agreement is this
// build's: the one installed can ask no less.
func (m *Machine) sayChecksOnItsOwn(streams IO, releaseBuild bool) {
	gates := m.upgradeGates()
	gates.NotRelease = !releaseBuild
	if gates.On() {
		fmt.Fprintln(streams.Out, checksOnItsOwn)
	}
}

// TakeNotices returns the lines this device has waiting for its user,
// oldest first, and removes them: each is shown by one command. A store
// that cannot be read gives none. The lines are hints after the fact,
// and a command the user ran for another reason must not fail over one.
func (m *Machine) TakeNotices() []string {
	lines, err := m.notices.Take()
	if err != nil {
		return nil
	}
	return lines
}

// tellNotices takes the waiting lines and says each on stderr, except
// the ones in said, which this command has already put in its own
// words.
func (m *Machine) tellNotices(streams IO, said ...string) {
	for _, line := range m.TakeNotices() {
		if !slices.Contains(said, line) {
			fmt.Fprintln(streams.Err, line)
		}
	}
}

// upgradedNotice is the line an installed build leaves for the next
// command, naming itself.
func upgradedNotice(version string) string {
	return "trajector upgraded itself to " + version + " in the background."
}

// agreementRevised is for a device that goes on recording under an
// earlier agreement.
const agreementRevised = "trajector: the data agreement now says that redaction is best-effort: " +
	"it can miss a secret, and what it misses is uploaded. Recording goes on under the version you accepted. " +
	"Do not record projects with secrets you cannot expose; trajector disable stops one. " +
	"trajector enable shows the new text, and PRIVACY.md lists what redaction can miss: " +
	"https://github.com/PublicAI01/trajector-cli/blob/main/PRIVACY.md"

// verifyAddr is where a newly installed build starts the proxy it
// checks itself with: loopback, on a port the system picks. The port
// every session reaches belongs to the proxy already serving there,
// which an upgrade does not touch.
const verifyAddr = "127.0.0.1:0"

// VerifyUpgrade is this build showing, right after an older build put
// it in place, that it can serve on this machine. It starts its proxy
// in this process, in a directory of its own with every trajector
// directory inside it and on a port of its own, asks it for its health
// the way a session's hook does, stops it, and removes the directory.
// An error is why it could not; the older build then puts itself back.
//
// Beyond making that directory in the state directory, nothing here
// reads or writes this device's own state, and nothing can leave the
// machine: the device token is not where this proxy looks for it, so
// it uploads nothing, and the OS keyring is never opened, so the check
// cannot stop to ask the user anything.
func (m *Machine) VerifyUpgrade(ctx context.Context) error {
	dir, err := m.deps.Layout.NewUpgradeVerifyDir()
	if err != nil {
		return fmt.Errorf("creating a directory to start the proxy in: %w", err)
	}
	defer os.RemoveAll(dir)
	env := map[string]string{}
	userdirs.Isolate(func(key, value string) { env[key] = value }, dir)
	layout, err := userdirs.Resolve(userdirs.Env{GOOS: runtime.GOOS, Getenv: func(key string) string { return env[key] }})
	if err != nil {
		return err
	}

	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", verifyAddr)
	if err != nil {
		return fmt.Errorf("binding %s: %w", verifyAddr, err)
	}
	// The same assembly a session's proxy is built from, on the
	// directories inside dir, except for where the device token is
	// looked for: a store that may consult the OS keyring would find this
	// device's real token there.
	a := Open(Deps{
		Layout:      layout,
		PlatformURL: m.deps.PlatformURL,
		Version:     m.deps.Version,
		ExecPath:    m.deps.ExecPath,
		ProxyAddr:   l.Addr().String(),
		Home:        dir,
	}).assembly()
	a.Tokens = tokenstore.Files(layout.SecretsDir())
	a.Listener = l
	serveCtx, stop := context.WithCancel(ctx)
	defer stop()
	served := make(chan error, 1)
	go func() { served <- proxyserve.Serve(serveCtx, a, 0, io.Discard, io.Discard) }()

	v := proxylife.For(layout, m.deps.Version, m.deps.ExecPath, a.Addr, nil).Settled(ctx)
	stop()
	serveErr := <-served
	if errors.Is(serveErr, context.Canceled) {
		serveErr = nil
	}
	switch {
	case v.Holder != proxylife.HolderOurs && serveErr != nil:
		return fmt.Errorf("the proxy did not start: %w", serveErr)
	case v.Holder == proxylife.HolderNone:
		return fmt.Errorf("nothing answered at %s", a.Addr)
	case v.Holder != proxylife.HolderOurs:
		return fmt.Errorf("the proxy at %s did not prove itself trajector's: %w", a.Addr, v.Reason)
	case v.Health.Version != m.deps.Version:
		return fmt.Errorf("the proxy reports version %s, not %s", v.Health.Version, m.deps.Version)
	case serveErr != nil:
		return fmt.Errorf("the proxy did not stop cleanly: %w", serveErr)
	}
	return nil
}

// settleRegistries removes the registry of every disabled project
// (unregisterDisabled), migrates the registry of every enabled project
// whose registry is in the layout before this build's, and then prunes
// it of the entries whose session file is gone. Last, each session
// file with an entry in two projects keeps only its entry in the
// nearer one (giveWay). It is for a command the user waits for, which
// no one stops: a migration writes every entry and takes as long as
// that takes. No step fails the caller: a migration left undone is done
// by the next reader of the project, and a registry left unpruned costs
// only time.
func (m *Machine) settleRegistries() {
	m.unregisterDisabled()
	grants := m.enabledGrants()
	for _, g := range grants {
		_ = m.registry.Migrate(g.ProjectIDHash, m.deps.Now(), follow.ProcessAlive)
		_, _ = m.registry.Prune(g.ProjectIDHash, m.deps.Now(), follow.ProcessAlive)
	}
	m.giveWay(grants)
}

// settleRegistriesApart removes the registry of every disabled project
// (unregisterDisabled), prunes the registry of every enabled project,
// and leaves each project whose registry waits for its migration to
// the one-shot reader. Last, each session file with an entry in two
// projects keeps only its entry in the nearer one (giveWay). It is for
// the finish of an upgrade, which the build that installed this one
// stops after a time of its own choosing: a migration stopped there
// would hold the project against every reader until its lock grew old,
// so none is run here. Nothing fails the caller, as in
// settleRegistries.
func (m *Machine) settleRegistriesApart(ctx context.Context) {
	m.unregisterDisabled()
	grants := m.enabledGrants()
	for _, g := range grants {
		_, err := m.registry.Prune(g.ProjectIDHash, m.deps.Now(), follow.ProcessAlive)
		m.leaveMigrationToReader(ctx, g.RootPath, err)
	}
	m.giveWay(grants)
}

// unregisterDisabled removes the registry of every project that has a
// revoked grant and no standing one, as disable does, cursors kept. A
// disable stopped between the two leaves the registry, and its entries
// keep every other project from making one for their session files
// while no hook of its own serves them. A project the routing table
// holds no grant of is left alone, and so is every project when the
// table cannot be read.
func (m *Machine) unregisterDisabled() {
	grants, err := m.routes.All()
	if err != nil {
		return
	}
	disabled := map[string]bool{}
	for _, g := range grants {
		if g.Revoked {
			disabled[g.ProjectIDHash] = true
		}
	}
	for _, g := range grants {
		if g.Stands() {
			delete(disabled, g.ProjectIDHash)
		}
	}
	for hash := range disabled {
		_ = m.registry.Unregister(hash)
	}
}

// giveWay leaves each session file one entry: of two in one enabled
// project that read the file at two paths, the one with the rest of its
// session, and of two in nested projects, the inner one's. The entry that
// stays goes on from the further of the two cursors. A registry not
// migrated yet takes no part, and a pair a reader holds is left to the
// next time.
func (m *Machine) giveWay(grants []routing.Grant) {
	for _, g := range grants {
		_, _ = m.registry.LeaveOneOfEach(g.ProjectIDHash)
		var nearer []string
		for _, n := range below(g.RootPath, grants) {
			nearer = append(nearer, n.ProjectIDHash)
		}
		_, _ = m.registry.GiveWay(g.ProjectIDHash, nearer)
	}
}

// nearerRoots is the root of every enabled project below root: the
// directories a walk of root leaves alone, since everything at or below
// one of them belongs to that project.
func (m *Machine) nearerRoots(root string) []string {
	var roots []string
	for _, g := range below(root, m.enabledGrants()) {
		roots = append(roots, g.RootPath)
	}
	return roots
}

// below is each of grants whose root lies below root.
func below(root string, grants []routing.Grant) []routing.Grant {
	var out []routing.Grant
	for _, g := range grants {
		if _, inside := consent.ProjectPosition(root, g.RootPath); inside && g.RootPath != root {
			out = append(out, g)
		}
	}
	return out
}

// enabledGrants is the grant of every enabled project, and none when
// the routing table cannot be read.
func (m *Machine) enabledGrants() []routing.Grant {
	grants, err := m.routes.Standing()
	if err != nil {
		return nil
	}
	return grants
}

// FinishUpgrade is what this build does once an older build has
// committed the install of it. It completes the injection of each
// enabled project that lacks a hook this release installs
// (completeEnabledProjects), then leaves the user's next command the
// lines that say what happened and what it asks of them, and last
// settles the session file registry of each enabled project
// (settleRegistriesApart). The registries come last because the build
// that runs this stops it after a time of its own, and the lines and
// the hooks are what the user is owed first. Those lines are
// that this build is installed; in how many projects it completed the
// hooks, when it did in any; that the data agreement changed with it,
// when this device accepted an earlier one; and what a pause still
// asks once the build is replaced, when one stands.
//
// The agreement pause itself is not set here: the next session sets
// it, as it does for any build that finds the agreement changed.
// Until then status and doctor present the pause from the consent
// record, the same way for a build installed by hand, which never runs
// this. A consent record or routing table this build cannot read
// leaves its line out, and that session says what it found instead. A
// project it could not complete fails it once the lines are left, so
// the install stays unfinished and is finished again. Running it again
// adds nothing that still waits.
func (m *Machine) FinishUpgrade(ctx context.Context) error {
	defer m.settleRegistriesApart(ctx)
	completed, repairErr := m.completeEnabledProjects()
	lines := []string{upgradedNotice(m.deps.Version)}
	if completed > 0 {
		lines = append(lines, completedNotice(completed))
	}
	if accepted, _, err := m.consent.AcceptedVersion(); err == nil && consent.Outdated(accepted) {
		lines = append(lines, "trajector: "+routing.PauseConsentReconfirm.Explain())
	} else if err == nil && accepted != "" && accepted != consent.AgreementVersion {
		lines = append(lines, agreementRevised)
	}
	if paused, err := m.routes.PausedReason(); err == nil {
		if next := paused.ExplainAfterUpgrade(); next != "" {
			lines = append(lines, next)
		}
	}
	if err := m.notices.Add(lines...); err != nil {
		return errors.Join(err, repairErr)
	}
	return repairErr
}
