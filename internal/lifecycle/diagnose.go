package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/apiproxy"
	"github.com/PublicAI01/trajector-cli/internal/claudesettings"
	"github.com/PublicAI01/trajector-cli/internal/consent"
	"github.com/PublicAI01/trajector-cli/internal/follow"
	"github.com/PublicAI01/trajector-cli/internal/follow/discover"
	"github.com/PublicAI01/trajector-cli/internal/proxylife"
	"github.com/PublicAI01/trajector-cli/internal/report"
	"github.com/PublicAI01/trajector-cli/internal/routing"
	"github.com/PublicAI01/trajector-cli/internal/selfupdate"
	"github.com/PublicAI01/trajector-cli/internal/spool"
	"github.com/PublicAI01/trajector-cli/internal/upload"
	"github.com/PublicAI01/trajector-cli/internal/userconfig"
)

// autoUpgrades is how this device keeps trajector up to date: whether
// it does, by the gates the session hook starts the check behind, and
// what the last background check found, read from the upgrade state
// file. configErr is the user config's own failure to read, which turns
// automatic upgrades off.
func (m *Machine) autoUpgrades(configErr error) report.AutoUpgradeState {
	st := m.upgradeGates()
	st.ConfigErr = configErr
	state, err := selfupdate.LoadState(m.deps.Layout.UpgradeState())
	if err != nil {
		st.StateErr = err
		return st
	}
	st.CheckedAt, st.Result, st.Installed, st.Error = state.CheckedAt, state.Result, state.Installed, state.Error
	if state.Result == selfupdate.ResultManaged {
		st.Manager = managerHandback[selfupdate.ManagerOf(m.deps.ExecPath)].name
	}
	return st
}

// sessionFileReading says how much a diagnosis pays to learn about the
// current project's session files.
type sessionFileReading int

const (
	// fromRegistry reads the registry alone: the files it holds, and
	// what it recorded about the search that ran when the project was
	// enabled. Every surface can afford this reading.
	fromRegistry sessionFileReading = iota
	// fromTree adds a second, more expensive reading: a walk of the
	// project's directory tree as it stands now. It finds the session
	// files no hook of trajector's ever reported, and what it could not
	// cover supersedes the registry's older record of the same. Only a
	// caller that acts on the difference asks for it.
	fromTree
	// fromTreeAsItStands is fromTree of a registry left as it stands: one
	// that waits for its migration is stated so, and not migrated.
	fromTreeAsItStands
)

// walks reports whether the reading walks the project's tree.
func (r sessionFileReading) walks() bool { return r != fromRegistry }

// migration is whether the reading migrates the registry it reads.
func (r sessionFileReading) migration() registryMigration {
	if r == fromTreeAsItStands {
		return asItStands
	}
	return migrateFirst
}

// diagnose resolves the device's full state, the one value status,
// doctor, and the bundle each render. Stores that fail to open or read
// surface inside the value where a surface can present them; only the
// project resolution itself can fail the call. The reading decides how
// the session files are learned about, and the value says which one it
// carries, so a surface never has to ask again.
func (m *Machine) diagnose(ctx context.Context, dir string, reading sessionFileReading) (report.Diagnosis, error) {
	d := report.Diagnosis{Version: m.deps.Version}
	cfg, err := userconfig.Read(m.deps.Layout.ConfigFile())
	d.ImageUpload = report.ImageUploadState{Placeholders: cfg.OmitsImagesAndDocuments(), ConfigErr: err}
	d.AutoUpgrades = m.autoUpgrades(err)
	st, err := m.observeProject(dir)
	if err != nil {
		return d, err
	}
	st.ReconfirmPending = reconfirmPending(st)
	d.Project = st
	if grants, err := m.routes.Standing(); err == nil {
		d.EnabledProjects = len(grants)
	}
	if st.Enabled {
		d.RequestedSettings = m.requestedSettingStatuses(st)
		// Read fresh every time: the configuration it reads is the
		// user's or their organization's and changes without notice,
		// and a cached reading would report a state that no longer is.
		policy := m.hookPolicy(st.Root)
		d.HookPolicy = &policy
		d.SessionFiles = m.sessionFilesState(st, reading)
	}
	d.ProxyIdleBetweenSessions = m.proxyIdleBetweenSessions()

	// Observe, never Settled: only callers that act on the verdict pay
	// to wait out a sibling's startup. A diagnosis reports the port as
	// it stands and must answer at once.
	d.Proxy = m.proxy.Observe(ctx)
	d.ProxyCannotStart = d.Proxy.Holder == proxylife.HolderNone && m.proxy.CannotStart()
	if proxylife.PortIsHeld(d.Proxy.Reason) {
		// Only a holder this device may not use is looked into, and
		// only for what the operating system says about it: a surface
		// that names the process the user can look at themselves,
		// never a judgement about what the program is. A holder that
		// answered the challenge without proof is not one of them, and
		// reading the port for it costs a scan of every process for a
		// process no surface may name.
		if holder, read := proxylife.HolderOf(ctx, d.Proxy.Addr); read {
			d.ProxyHolder = report.HolderProcess{PID: holder.PID, Name: holder.Name}
		}
	}
	if st.Enabled && d.Proxy.Holder == proxylife.HolderOurs {
		if reply, err := m.proxy.Selfcheck(ctx, st.Token); err == nil {
			d.Selfcheck = &reply
		}
	}

	sp, spoolErr := m.spool()
	var days []spool.DaySummary
	if spoolErr == nil {
		days, spoolErr = sp.Summary()
	}
	spoolDir := m.deps.Layout.SpoolDir()
	if spoolErr != nil {
		d.Spool = report.SpoolState{Dir: spoolDir, OpenErr: spoolErr}
	} else {
		d.Spool = report.SpoolState{
			Dir:         spoolDir,
			Usage:       sp.Usage(),
			Quota:       sp.Quota(),
			WritableErr: sp.Writable(),
			Days:        days,
		}
		d.Spool.OldestRecord = oldestWaiting(sp)
		d.Spool.Held = heldRecords(sp)
	}

	rec, err := apiproxy.ReadDropped(m.deps.Layout.DroppedCaptures())
	d.Dropped = report.DroppedState{DroppedRecord: rec, Err: err}
	d.Uploads = upload.LoadState(m.deps.Layout.UploadDir())
	d.RejectedDir = m.deps.Layout.RejectedDir()
	d.Rejected, d.RejectedErr = upload.ListRejected(d.RejectedDir)
	d.Handshake = m.handshake()
	d.Standings = upload.LoadStandings(m.deps.Layout.UploadDir(), m.deps.Version, m.deps.Now())
	// The quarantine-only standing is derived here and nowhere else:
	// this is the one place that knows both halves of it — that the
	// spool has nothing left to send, and that batches are waiting in
	// quarantine. The sentence it prints still belongs to the standing.
	if d.Spool.OpenErr == nil && d.Spool.Usage == 0 && len(d.Rejected) > 0 {
		d.Standings = append(d.Standings, upload.Standing{Reason: upload.QuarantineOnly})
	}

	if path, moved := m.claude().UnreadUserSettingsPath(); moved {
		d.StaleDiscoveryHook = claudesettings.HasHook(path, claudesettings.DiscoveryMarker)
	}

	_, paired, err := m.tokens.DeviceToken()
	d.TokenStore = report.TokenStoreState{Paired: paired, Err: err}
	return d, nil
}

// heldRecords counts what the spool keeps on this machine because
// this build could not mask it. It is the one reading of the held
// slot: a slot that cannot be read counts as empty, because it holds
// nothing a surface must act on and a reading failure there is not a
// diagnosis of its own.
func heldRecords(sp *spool.Spool) report.HeldRecords {
	held, err := sp.Held()
	if err != nil {
		return report.HeldRecordsOf(nil)
	}
	return report.HeldRecordsOf(held)
}

// oldestWaiting is when the oldest record still in the spool was
// captured, of whichever kind that is: status reports one wait.
func oldestWaiting(sp *spool.Spool) time.Time {
	oldest, _ := sp.OldestEntry()
	return oldest
}

// Project resolves the full consent status of the project dir belongs
// to: the nearest enabled root at or above dir, or dir itself when no
// enabled root covers it. A store that cannot be read surfaces as the
// error; the zero fields of a partial status are never presented as
// facts.
func (m *Machine) Project(dir string) (report.ProjectStatus, error) {
	return failOnUnreadableTable(m.observeProject(dir))
}

// projectAt is Project for the project rooted at dir exactly, whether or
// not a root above dir is enabled. It is enable's question: enabling
// means the directory it runs in.
func (m *Machine) projectAt(dir string) (report.ProjectStatus, error) {
	return failOnUnreadableTable(m.observe(dir, m.routes.Active))
}

// partOfProject is the sentence that names the project a command acts
// on when dir is below that project's root, and false at the root.
func partOfProject(dir string, st report.ProjectStatus) (string, bool) {
	if canonical, err := consent.CanonicalRoot(dir); err != nil || canonical == st.Root {
		return "", false
	}
	return fmt.Sprintf("This directory is part of the project at %s.", st.Root), true
}

func failOnUnreadableTable(st report.ProjectStatus, err error) (report.ProjectStatus, error) {
	if err == nil && st.TableUnreadable != nil {
		return st, st.TableUnreadable
	}
	return st, err
}

// observeProject is Project for a caller that reports what it finds
// rather than acts on it. A routing table that exists and cannot be
// read is carried in the status instead of failing the call: which
// projects are enabled is then unknown, and that is exactly what
// status, doctor and a session hook must be able to say. Project
// still fails on it, because a caller that acts on a grant must never
// act on the zero one.
func (m *Machine) observeProject(dir string) (report.ProjectStatus, error) {
	return m.observe(dir, m.routes.Nearest)
}

// observe is observeProject with the grant dir's project stands on
// looked up by lookup, from dir in its canonical form.
func (m *Machine) observe(dir string, lookup func(string) (routing.Grant, bool, error)) (report.ProjectStatus, error) {
	root, err := consent.CanonicalRoot(dir)
	if err != nil {
		return report.ProjectStatus{}, err
	}
	grant, enabled, err := lookup(root)
	if enabled {
		root = grant.RootPath
	}
	st := report.ProjectStatus{Root: root, Hash: consent.ProjectIDHash(root)}

	if unreadable, ok := errors.AsType[*routing.UnreadableError](err); ok {
		st.TableUnreadable = unreadable
	} else if err != nil {
		return st, err
	}
	if enabled {
		st.Enabled = true
		st.Token = grant.Token
		st.Upstream = grant.Upstream
		st.UpstreamMoved = grant.UpstreamMoved
		st.GrantHash = grant.ProjectIDHash
		st.Shape = grant.Shape
		st.EarlierSkipped = grant.EarlierSkipped
		st.GrantedAt, _ = grant.GrantedAtTime()
	}
	if st.TableUnreadable == nil {
		if st.PauseReason, err = m.routes.PausedReason(); err != nil {
			return st, err
		}
	}

	settings := st.SettingsPath()
	if url, ok := claudesettings.InjectedBaseURL(settings); ok {
		st.InjectedBaseURL = url
		st.InjectedToken, _ = claudesettings.TokenFromBaseURL(url)
	}
	st.Hooks = claudesettings.InstalledProjectHooks(settings)
	onFile, injected := claudesettings.InjectionShape(settings)
	st.Injected = injected
	st.InjectionAgrees = injectionAgrees(st, onFile)

	st.WindowsSideClaude = claudesettings.WindowsSideClaude(root, "")

	m.readConsent(&st)
	return st, nil
}

// readConsent fills in what the consent record says about st's
// project. A record that cannot be read is reported in st, not
// returned as a failure of the whole reading: the pause it causes is
// exactly what status and doctor exist to show, and they can only show
// it if they still get a status.
func (m *Machine) readConsent(st *report.ProjectStatus) {
	version, _, err := m.consent.AcceptedVersion()
	st.AgreementVersion = version
	if err != nil {
		st.ConsentPath, st.ConsentErr = m.consent.Path(), err
		return
	}
	state, ok, err := m.consent.ProjectState(st.Hash)
	if err != nil {
		st.ConsentPath, st.ConsentErr = m.consent.Path(), err
		return
	}
	if ok {
		st.ConsentState = state
	}
}

// reconfirmPending reports a device whose accepted agreement is not
// the one this build asks for while the routing table holds no pause:
// the build was replaced, by `trajector upgrade` or by hand, and no
// session hook has run since to set the reconfirm pause. A diagnosis
// presents it as that pause, because it is the state the next session
// hook puts the device in and the remedy is the same command. It is
// not part of observeProject: until a session hook sets the pause, a
// session already running still records, and its hooks must not be
// told that it does not. Neither a routing table that cannot be read,
// which leaves the pause unknown and is its own finding, nor a pause
// that already stands adds this one: the device is told one pause.
func reconfirmPending(st report.ProjectStatus) bool {
	return st.TableUnreadable == nil && st.PauseReason == "" &&
		st.AgreementVersion != "" && st.AgreementVersion != consent.AgreementVersion
}

// injectionAgrees holds the injection read from the settings file
// against the grant: it is the injection the grant calls for when it
// stands in the grant's shape and, in the shape that carries a base
// URL, carries this project's own token. Which hooks stand is not
// asked: an injection short of a hook is completed in place, and a
// whole rewrite would respell a base URL that already routes. It is
// decided here because this is the one place that has read both.
func injectionAgrees(st report.ProjectStatus, onFile routing.Shape) bool {
	if !st.Enabled || onFile != st.Shape {
		return false
	}
	return st.Shape == routing.WithoutProxy || st.InjectedToken == st.Token
}

// sessionFilesState turns the project's registry into counts and
// sizes: it stats the registered files to measure what is not read yet
// and opens none of them. Every count here is of what the project
// still reads, so one run can never hold two accounts of that.
func (m *Machine) sessionFilesState(st report.ProjectStatus, reading sessionFileReading) report.SessionFilesState {
	registered := m.sessionFiles(st.Hash, reading.migration())
	state := report.SessionFilesState{
		Err:               registered.Err,
		Gaps:              registered.Gaps,
		Signals:           registered.Signals,
		UnreadableEntries: registered.Unreadable,
	}
	for _, f := range registered.Files {
		if f.MainSession() {
			state.Sessions++
			if f.Outside {
				state.Outside++
			}
		}
		if at, ok := f.LastRead(); ok && at.After(state.LastReadAt) {
			state.LastReadAt = at
		}
		if s, err := follow.StatFile(f.Path); err == nil {
			state.BytesBehind += f.Behind(s)
		}
	}
	// A registry that could not be read leaves the walk nothing to be
	// held against, and a project Claude Code opens from the Windows
	// side keeps its session files on that side, where this process
	// cannot reach; the diagnosis already says so.
	if !reading.walks() || state.Err != nil || st.WindowsSideClaude {
		return state
	}
	return m.readProjectTree(state, st, registered.Paths)
}

// readProjectTree takes the second reading: it walks the project's tree
// once and holds what it found against paths, the path of every entry
// the registry keeps, those this build does not read included, and
// against the entries of every other project. Such an entry is
// registered, and a search that called its path unregistered would ask
// the user to register what is registered already. The counts above
// come from what this build reads, which is a different question.
//
// It registers nothing: registering is enable's and the session hooks'
// alone. Where it found sessions the registry does not hold, it places
// one file the way a registration does and removes it again, to learn
// whether the registry takes a new entry at all.
func (m *Machine) readProjectTree(state report.SessionFilesState, st report.ProjectStatus, paths []string) report.SessionFilesState {
	found, err := discover.Walk(st.Root, m.claude().ConfigDir, m.nearerRoots(st.Root))
	if err != nil {
		state.WalkErr = err
		return state
	}
	held := make(map[string]bool, len(paths))
	for _, path := range paths {
		held[path] = true
	}
	state.Walked = true
	state.Gaps = found.Gaps
	var unheld []string
	for _, path := range found.Sessions {
		if !held[path] {
			unheld = append(unheld, path)
		}
	}
	elsewhere := m.registry.Holders(st.Hash, unheld)
	for _, path := range unheld {
		if elsewhere[path] != "" {
			continue
		}
		state.Unregistered++
		if earlierThanGrant(path, st.GrantedAt) {
			state.Earlier++
		}
	}
	// A registry that refuses a new entry leaves every session written
	// since unregistered, and a hook that fails to register one goes on
	// without saying so; the refusal is said nowhere but here. Only
	// sessions the registry does not hold pay for asking, and a
	// question that could not be asked leaves the reading that failed
	// to say why.
	if state.Unregistered > 0 {
		if asked, refused := m.registry.TakesNewEntries(st.Hash); asked {
			state.NewEntryRefused = refused
		}
	}
	return state
}

// earlierThanGrant reports that the file at path was last written
// before the project was enabled, which is what separates a session
// no hook could have reported from one a hook should have. A file
// this process cannot stat, and a grant with no readable time, answer
// false: the sessions this device cannot date are the ones it must
// not explain away.
func earlierThanGrant(path string, grantedAt time.Time) bool {
	if grantedAt.IsZero() {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.ModTime().Before(grantedAt)
}

// proxyIdleBetweenSessions reports that every enabled project on this
// device records without the proxy. On such a device the resident
// process lives only while a session runs, which is the healthy state,
// not a fault: a surface must not read a proxy that is absent between
// sessions as something to repair. The shape is read from the grants,
// the same record a repair reasons from, so one doctor run cannot
// pass an idle proxy and then rewrite a project into needing it. It is
// false when no project is enabled, because then there is nothing the
// reading is about, and false when the routing table cannot be read:
// an unreadable table is its own finding, and a surface that read it
// as "nothing uses the proxy" would hide one.
func (m *Machine) proxyIdleBetweenSessions() bool {
	grants, err := m.routes.All()
	if err != nil {
		return false
	}
	enabled := 0
	for _, g := range grants {
		if g.Revoked {
			continue
		}
		enabled++
		if g.Shape != routing.WithoutProxy {
			return false
		}
	}
	return enabled > 0
}
