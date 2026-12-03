package proxyserve

import (
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/apiproxy"
	"github.com/PublicAI01/trajector-cli/internal/follow"
	"github.com/PublicAI01/trajector-cli/internal/routing"
	"github.com/PublicAI01/trajector-cli/internal/sessionread"
)

// sweepInterval is how often a served proxy looks at the hot files on
// its own. Hooks are the main way a file gets read while a session
// runs; the sweep covers a session whose hooks are disabled, a proxy
// that started after the session did, and a session killed before its
// last hook ran. A cold file is looked at in two cases only, both
// stated at sweep: a project whose reading the spool stopped for want
// of room, and the entries readLeftBehind picks out. Otherwise a hook
// naming it is what makes it hot again. Only tests change it.
var sweepInterval = 5 * time.Minute

// coolGrace is how long a hot file with no running process behind it
// may stay unchanged before the sweep reads it to its end, flushes,
// and marks it cold. It is longer than one sweep so that a process the
// registry cannot see — a shell that exited with the hook — does not
// cool a session that is merely thinking.
const coolGrace = 10 * time.Minute

// maxProgressBody bounds one progress report. A report is one path
// and two numbers; anything past this is not one.
const maxProgressBody = 1 << 16

// tailer reads registered session files from inside the served proxy:
// one file at once when a hook reports it gained lines, and the hot
// set on a cadence. It is the resident half of session reading; the
// rule for what a read stores is sessionread's, shared with the
// one-shot reader a hook starts when no proxy is up.
type tailer struct {
	reader sessionread.Reader
	routes *routing.Store
	alive  func(pid int) bool
	// nudge hands the flush cadence a flush a hook's read made due.
	// Reading on a hook's word may not upload on the hook's clock, so
	// what the hook path asks for it asks here.
	nudge *flushNudge

	mu sync.Mutex
	// lastActivity is when a hot file last gained lines or was named
	// by a hook. attended reports whether, at the last look, a process
	// behind a hot file was still running. Both feed idle exit.
	lastActivity time.Time
	attended     bool
}

// liveness is what idle exit reads: the activity clock and whether a
// session process is still running.
func (t *tailer) liveness() apiproxy.Liveness {
	t.mu.Lock()
	defer t.mu.Unlock()
	return apiproxy.Liveness{LastActivity: t.lastActivity, Attended: t.attended}
}

func (t *tailer) touch(now time.Time) {
	t.mu.Lock()
	if now.After(t.lastActivity) {
		t.lastActivity = now
	}
	t.mu.Unlock()
}

func (t *tailer) setAttended(attended bool) {
	t.mu.Lock()
	t.attended = attended
	t.mu.Unlock()
}

// handler serves the progress endpoint. A report is accepted as soon
// as it parses and names a registered file of an enabled project, and
// the read it asks for runs before the answer: it is one file, read
// from this device's own disk, and the caller needs the verdict on
// whether the file was read at all. A flush is not that — it opens
// the network and may take minutes on a slow link — so the answer
// never waits for one. The caller is a hook on the critical path of a
// session, held to a budget of seconds and killed past it, so the
// only thing it may ever wait for here is that one local read.
func (t *tailer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ev apiproxy.Progress
		if err := json.NewDecoder(io.LimitReader(r.Body, maxProgressBody)).Decode(&ev); err != nil || ev.ProjectIDHash == "" || ev.Path == "" {
			http.Error(w, "a progress report names a project and a path", http.StatusBadRequest)
			return
		}
		if !t.progress(ev) {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
}

// progress acts on one report: the session the named file belongs to
// is read, its agent files included. The heat is not written here.
// The hook marked the session hot — or cold, when it ended — before
// it reported, so the entries already say what the hook knows, and a
// second writer of the same fields could only take them back in time.
// The flush the read may have made due is left to the flush cadence;
// a session's end asks it for every record at once, because that
// session has no later report coming. It reports whether the file was
// one this device reads.
func (t *tailer) progress(ev apiproxy.Progress) bool {
	project, ok := t.project(ev.ProjectIDHash)
	if !ok {
		return false
	}
	batch, err := t.reader.Registry.SessionFiles(ev.ProjectIDHash, ev.Path)
	if err != nil {
		return false
	}
	found := false
	paths := make([]string, 0, len(batch))
	for _, f := range batch {
		found = found || f.Path == ev.Path
		if f.Attended(t.alive) {
			t.setAttended(true)
		}
		paths = append(paths, f.Path)
	}
	if !found {
		return false
	}
	t.touch(t.reader.Now())
	t.reader.Read(project, paths)
	t.nudge.ask(ev.End)
	return true
}

// sweep looks at every hot file once: one that grew is read, one whose
// process is gone and that has not grown for coolGrace is read to its
// end and cooled. A project whose reading the spool stopped for want
// of room is first read through, every file of it whatever its heat,
// as the one-shot reader reads a project: a file such a reading never
// reached holds no trace of its own, and the session it belongs to may
// have ended or gone quiet for a day since. Other cold files are not
// looked at. What the sweep learned about running processes is what
// idle exit reads until the next sweep or the next report. It reports
// whether it read any file and whether it cooled any; the flush that
// makes due is the caller's.
//
// A reading that stops a project's run — no room in the spool, or
// recording paused — would stop the next one too, so the sweep reads
// no further file of that project this time. It still names and cools
// the project's sessions as it would.
//
// onStart marks the sweep a proxy runs on its way in, which also reads
// the cold entries that readLeftBehind picks out. Every look at a
// project shares one listing of its registry: the entries readLeftBehind
// reads are cold, so reading them changes none of the hot ones.
func (t *tailer) sweep(onStart bool) (read, cooled bool) {
	now := t.reader.Now()
	projects, err := t.reader.Registry.Projects()
	if err != nil {
		return false, false
	}
	attended := false
	for _, hash := range projects {
		project, ok := t.project(hash)
		if !ok {
			continue
		}
		contents, err := t.reader.Registry.Contents(hash)
		if err != nil {
			continue
		}
		files := contents.Files
		stopped := false
		readOne := func(path string) {
			if !stopped {
				stopped = !t.reader.Read(project, []string{path})
			}
		}
		if onStart && t.readLeftBehind(files, now, readOne) {
			read = true
		}
		if contents.Unfinished != "" && !stopped {
			paths := make([]string, 0, len(files))
			for _, f := range files {
				paths = append(paths, f.Path)
			}
			through := t.reader.ReadEvery(project, paths, contents.Unfinished)
			stopped = !through
			read = read || through
			if files, err = t.reader.Registry.Files(hash); err != nil {
				continue
			}
		}
		for _, f := range files {
			if !f.Hot(now, t.alive) {
				continue
			}
			st, err := follow.StatFile(f.Path)
			if err != nil {
				continue
			}
			grew := f.LeftToRead(st)
			switch {
			case f.Attended(t.alive):
				attended = true
				if grew {
					t.touch(now)
					readOne(f.Path)
					read = true
				}
			case grew:
				t.touch(now)
				_ = t.reader.Registry.Warm(hash, f.Path, 0, now)
				readOne(f.Path)
				read = true
			case f.QuietFor(now) >= coolGrace:
				readOne(f.Path)
				_ = t.reader.Registry.Cool(hash, f.Path)
				cooled = true
			}
		}
	}
	t.setAttended(attended)
	return read, cooled
}

// readLeftBehind reads, of a project's registered files, the cold
// entries kept from earlier builds that have lines left to read, and
// reports whether it read any. A session that ended while an earlier
// build was the resident process is cold, and that build never read
// these entries, so the first sweep of this one is the read they are
// owed. Every other cold file stays unread until a hook names it
// again, or until its project is read through after a reading the
// spool stopped.
func (t *tailer) readLeftBehind(files []follow.File, now time.Time, readOne func(path string)) bool {
	read := false
	for _, f := range files {
		if !f.KeptFromEarlierBuilds() || f.Hot(now, t.alive) {
			continue
		}
		st, err := follow.StatFile(f.Path)
		if err != nil || !f.LeftToRead(st) {
			continue
		}
		readOne(f.Path)
		read = true
	}
	return read
}

// project is the enabled project a registry belongs to, by hash. A
// project with no standing grant has nothing read for it. A registry
// this process could not migrate, or that another process is
// migrating, is not read this time.
func (t *tailer) project(hash string) (sessionread.Project, bool) {
	grants, err := t.routes.All()
	if err != nil {
		return sessionread.Project{}, false
	}
	for _, g := range grants {
		if g.ProjectIDHash == hash && !g.Revoked {
			if t.reader.Registry.Migrate(hash, t.reader.Now(), t.alive) != nil {
				return sessionread.Project{}, false
			}
			return sessionread.ProjectOf(g), true
		}
	}
	return sessionread.Project{}, false
}
