package lifecycle

import (
	"context"
	"fmt"

	"github.com/PublicAI01/trajector-cli/internal/apiproxy"
	"github.com/PublicAI01/trajector-cli/internal/claudesettings"
	"github.com/PublicAI01/trajector-cli/internal/consent"
	"github.com/PublicAI01/trajector-cli/internal/report"
	"github.com/PublicAI01/trajector-cli/internal/routing"
	"github.com/PublicAI01/trajector-cli/internal/sessionread"
	"github.com/PublicAI01/trajector-cli/internal/spool"
)

// reader is the one rule for reading session files, bound to this
// device's stores and to the spool the caller opened for it.
func (m *Machine) reader(sp *spool.Spool) sessionread.Reader {
	return sessionread.Reader{
		Registry:  m.registry,
		Routes:    m.routes,
		Spool:     sp,
		Version:   m.deps.Version,
		ReaderLog: m.deps.Layout.ReaderLog(),
		Home:      m.deps.Home,
		Now:       m.deps.Now,
	}
}

// spawnReader starts the process that reads projectDir's registered
// files, and returns as soon as it is started. The hook that calls
// this is on the session's critical path, so reading happens in a
// process the session never waits for; the process inherits none of
// the hook's streams, which keeps the hook's own output empty. It
// goes through the same starter the proxy does, so one suite-wide
// choice covers both processes a hook can leave behind.
func (m *Machine) spawnReader(ctx context.Context, projectDir string) error {
	_, err := m.deps.Spawn(ctx, m.deps.ExecPath, claudesettings.HookArgv(claudesettings.HookRead, projectDir), "")
	return err
}

// readEarlierSessions has the session files a command just registered
// read without waiting for a session hook to name one of them. The
// resident process reads a file on a hook's word and, on its own,
// looks only at the files of sessions that are running; a file
// registered from outside a session belongs to neither set, so the
// command that registered it is what asks for it to be read.
//
// The two shapes of the ask are the two the hook path already has: a
// resident process is told about each session by name, and where none
// is up a one-shot reader is started for the project, which reads
// every registered file and brings the resident process up on its way
// out. One failed report is enough to fall back — the reader covers
// every file, so reporting the rest after it would read them twice.
// Each report names a session's own file and asks for it to be read
// to its end, so the agent files beside it are read with it.
//
// Nothing here waits for the reading to finish, and the error means
// only that no reader took the ask: both shapes refused, which is the
// device where no resident process is up and none can be started. The
// sweep that looks at what a registration just marked runs inside
// that same resident process, so it is no fallback here. The fallback
// is the next session of this project: its hook names the session, and
// the reading starts from where the entry stands. The files are
// registered either way, so the caller states this rather than fails
// on it.
func (m *Machine) readEarlierSessions(ctx context.Context, st report.ProjectStatus, sessions []string) error {
	for _, path := range sessions {
		if err := m.proxy.Progress(ctx, apiproxy.Progress{ProjectIDHash: st.Hash, Path: path, End: true}); err != nil {
			if spawnErr := m.spawnReader(ctx, st.Root); spawnErr != nil {
				return fmt.Errorf("the resident process did not take the report (%v) and no reader could be started: %w", err, spawnErr)
			}
			return nil
		}
	}
	return nil
}

// ReadSessionFiles reads the files registered for a project once, on
// behalf of the session that just ran, and exits. It is the body of the
// detached process a session hook starts when no resident process is
// up to read on the hook's word. It never blocks a session — the hook
// released it — and it says nothing: its streams are the null device,
// and it reports no outcome.
//
// For a project whose grant stands, one run does three things, in this
// order:
//   - it migrates the project's registry to this build's layout. A
//     caller that may not wait for a migration starts this process to
//     have it done. A registry this run cannot migrate, or one another
//     process is migrating, is not read this time.
//   - it hands every registered entry of the project to one reader, and
//     what the reader consumes is stored in the spool. A failure to read
//     one file is left behind so the next file, and the next run, still
//     make progress. A spool with no room stops the run, and the resident
//     process reads the project through once it has room again.
//   - it brings the resident process up on the way out, whatever the
//     read did: it is the one flusher, and it drains whatever the spool
//     holds — the records just written, and any a previous run left
//     behind because no flusher was up to send them.
//
// A spool that cannot be opened ends the run before the migration;
// the resident process is still brought up.
//
// A directory no standing grant covers gets none of the three, and its
// registry waits for a command to migrate it. The grant is the
// project's consent, and the resident process asks it the same. A
// project is read with or without an injection in its settings file:
// the hooks that report a session may stand without one.
//
// A project the routing table does not clear is nothing to read
// either: the reader asks the table the same question the proxy asks
// before it records, so a device-wide pause stops every recording
// path and not only the one the proxy is on. It stops neither
// forwarding nor the flusher, which is why it leaves the way out
// alone. What each record states about this client is the shape the
// grant records, never a reading of the settings file, so a
// hand-edited file cannot make two runs disagree about one project.
func (m *Machine) ReadSessionFiles(ctx context.Context, projectDir string, streams IO) {
	root, err := consent.CanonicalRoot(projectDir)
	if err != nil {
		return
	}
	g, ok, err := m.routes.Nearest(root)
	if err != nil || !ok {
		return
	}
	defer func() { _ = m.EnsureProxy(ctx, projectDir, streams) }()

	sp, err := m.spool()
	if err != nil {
		return
	}
	project := sessionread.ProjectOf(g)
	registered := m.sessionFiles(project.Hash, migrateFirst)
	var paths []string
	for _, f := range registered.Files {
		paths = append(paths, f.Path)
	}
	m.reader(sp).ReadEvery(project, paths, registered.Unfinished)
}

// injectionValue names, for a record, what this client did with the
// project's traffic: forwarded it, or only read the files it left. It
// is the wire spelling of the shape the grant records.
func injectionValue(shape routing.Shape) string {
	return sessionread.InjectionValue(shape)
}
