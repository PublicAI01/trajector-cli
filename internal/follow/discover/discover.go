// Package discover finds the session files Claude Code already keeps for
// an enabled project, so they can be registered for reading.
//
// Claude Code stores the files of a session under
// <configDir>/projects/<name>/, where <name> is computed from the working
// directory the session ran in. This package goes the same direction:
// it walks the project's own directory tree, computes the name each
// directory would have, and looks that one name up. The projects
// directory itself is never listed. The names of projects that were
// never enabled are therefore never constructed, and no code path in
// this package can touch their files.
//
// Only directory names are observed. Nothing here opens a session file:
// the result carries paths and file modification times, never content.
//
// Known gaps, stated as facts: a directory reached through a spelling
// variant on a case-insensitive file system, or a session whose
// directory name was overridden through CLAUDE_CODE_PROJECT_DIR_NAME,
// has a name this walk does not compute and is not found. Only rooted
// POSIX paths are supported; Windows drive letters are not.
package discover

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"golang.org/x/text/unicode/norm"

	"github.com/PublicAI01/trajector-cli/internal/follow"
)

// Limit bounds how many directories one walk visits. A walk that would
// visit more stops and reports it: silently leaving a subtree unseen
// would hide sessions the user asked to contribute.
const Limit = 50_000

// nameLimit is the longest name Claude Code writes unhashed.
const nameLimit = 200

// projectsDir is the directory under Claude Code's configuration
// directory that holds one directory per working directory Claude Code
// has run in.
const projectsDir = "projects"

// UnderSessionFiles reports whether path lies strictly inside the
// directory Claude Code keeps session files under, given its
// configuration directory. It decides by name alone: nothing is
// opened, and neither path need exist. A path outside that directory
// names a file no Claude Code of this configuration wrote, so this is
// what a caller handed a path from elsewhere asks before it acts on
// it.
func UnderSessionFiles(configDir, path string) bool {
	rel, err := filepath.Rel(filepath.Join(configDir, projectsDir), path)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Result is what one walk found.
type Result struct {
	// Files are the absolute paths of every session file found: the
	// main <sid>.jsonl files and the agent-*.jsonl and agent-*.meta.json
	// files that follow.AgentFiles lists under <sid>/.
	Files []string
	// Sessions are the absolute paths of the main <sid>.jsonl files,
	// the subset of Files that is a session's own file. The walk knows
	// which file is which as it reads the directory, so a caller that
	// holds what was found against a registry asks here rather than
	// deciding it again from a path.
	Sessions []string
	// Oldest is the modification time of the oldest main session file,
	// or the zero time when none was found.
	Oldest time.Time
	// mods is when each main session file found was last written, by
	// path. Oldest is the oldest of them, and a filter over the
	// sessions answers its own oldest from here rather than looking
	// at the files a second time.
	mods map[string]time.Time
	// visited counts the directories the walk looked at.
	visited int
	// Gaps is what this walk could not cover, in the one form the
	// registry keeps and every surface states: the tree held more
	// directories than Limit, a directory's encoded name is shared, or
	// a directory's entries could not be listed. Everything found
	// before a gap is kept.
	Gaps follow.Gaps
}

// Encode maps a project directory to the name Claude Code stores its
// session files under.
//
//exportsurface:keep test support: tests place session files under the name Claude Code stores them under
func Encode(path string) string {
	name, _ := encode(path)
	return name
}

// encode also reports whether the name carries the hash suffix that
// Claude Code appends to over-long names.
func encode(path string) (string, bool) {
	units := utf16.Encode([]rune(norm.NFC.String(path)))
	name := make([]byte, len(units))
	for i, u := range units {
		name[i] = encodedUnit(u)
	}
	if len(name) <= nameLimit {
		return string(name), false
	}
	return string(name[:nameLimit]) + "-" + strconv.FormatInt(abs(javaHash(units)), 36), true
}

// encodedUnit is the byte Claude Code writes for one UTF-16 unit of a
// project path: an ASCII letter or digit as itself, anything else as '-'.
func encodedUnit(u uint16) byte {
	if (u >= 'a' && u <= 'z') || (u >= 'A' && u <= 'Z') || (u >= '0' && u <= '9') {
		return byte(u)
	}
	return '-'
}

// javaHash is the String.hashCode of a UTF-16 string: h = 31*h + unit,
// wrapping in a signed 32-bit integer.
func javaHash(units []uint16) int32 {
	var h int32
	for _, u := range units {
		h = (h << 5) - h + int32(u)
	}
	return h
}

// abs widens before negating so the most negative 32-bit value does not
// stay negative.
func abs(h int32) int64 {
	if h < 0 {
		return -int64(h)
	}
	return int64(h)
}

// Walk finds the session files Claude Code keeps for root and every
// directory under it, by building each directory's encoded name and
// looking it up directly. It never lists the projects directory: a
// directory that is not under root has no name computed for it, so its
// session files stay out of reach.
//
// Every subdirectory is visited, .git and node_modules included;
// symbolic links are not followed, and neither is a directory in
// nearer: the root of another enabled project below root, whose
// directories and session files belong to that project. Both root and
// configDir must be absolute. A project directory that holds no
// session file is not an error.
func Walk(root, configDir string, nearer []string) (Result, error) {
	return walk(root, configDir, nearer, Limit)
}

func walk(root, configDir string, nearer []string, limit int) (Result, error) {
	if !filepath.IsAbs(root) {
		return Result{}, fmt.Errorf("discover: root %q is not absolute", root)
	}
	if !filepath.IsAbs(configDir) {
		return Result{}, fmt.Errorf("discover: config dir %q is not absolute", configDir)
	}
	root = filepath.Clean(root)
	projects := filepath.Join(configDir, projectsDir)
	apart := make(map[string]bool, len(nearer))
	for _, dir := range nearer {
		apart[filepath.Clean(dir)] = true
	}

	var res Result
	err := filepath.WalkDir(root, func(dir string, d fs.DirEntry, err error) error {
		if err != nil {
			if dir == root {
				return err
			}
			res.Gaps.Unreadable = append(res.Gaps.Unreadable, dir)
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		if dir == projects || (dir != root && apart[dir]) {
			return filepath.SkipDir
		}
		if res.visited == limit {
			res.Gaps.Truncated = true
			return filepath.SkipAll
		}
		res.visited++

		name, hashed := encode(dir)
		hit := filepath.Join(projects, name)
		if !isDir(hit) {
			return nil
		}
		if !hashed {
			matches := trie(name)
			if len(matches) != 1 || matches[0] != dir {
				res.Gaps.Ambiguous = append(res.Gaps.Ambiguous, follow.Ambiguity{Dir: dir, Name: name, Matches: matches})
				return nil
			}
		}
		return collect(hit, &res)
	})
	res.Oldest = oldestOf(res.mods)
	return res, err
}

// isDir reports whether path is a directory. A path that cannot be
// read is not one.
func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// oldestOf is the earliest of the times a walk observed, and the zero
// time when it observed none.
func oldestOf(mods map[string]time.Time) time.Time {
	var at time.Time
	for _, mod := range mods {
		if at.IsZero() || mod.Before(at) {
			at = mod
		}
	}
	return at
}

// OnlySessions is this result with only the sessions keep answers for,
// each with the agent files found under the session's own directory.
// keep is asked about the path of every main session file found. What
// the walk could not cover is carried over whole and not filtered by
// session: a directory under a session that keep drops stays a gap. An
// agent file whose session's own file the walk did not find is dropped:
// keep judges a session, and nothing here can say which session that
// file's is without the file that names it.
func (r Result) OnlySessions(keep func(session string) bool) Result {
	out := Result{visited: r.visited, Gaps: r.Gaps, mods: make(map[string]time.Time)}
	kept := make(map[string]bool, len(r.Sessions))
	for _, path := range r.Sessions {
		if !keep(path) {
			continue
		}
		kept[follow.SessionOf(path)] = true
		out.Sessions = append(out.Sessions, path)
		out.mods[path] = r.mods[path]
	}
	for _, path := range r.Files {
		if kept[follow.SessionOf(path)] {
			out.Files = append(out.Files, path)
		}
	}
	out.Oldest = oldestOf(out.mods)
	return out
}

// collect gathers the session files of one project directory that has
// been attributed to exactly one working directory.
func collect(hit string, res *Result) error {
	entries, err := os.ReadDir(hit)
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := filepath.Join(hit, e.Name())
		switch {
		case e.Type().IsRegular() && follow.IsSessionFile(e.Name()):
			info, err := e.Info()
			if err != nil {
				return err
			}
			res.Files = append(res.Files, p)
			res.Sessions = append(res.Sessions, p)
			if res.mods == nil {
				res.mods = make(map[string]time.Time)
			}
			res.mods[p] = info.ModTime()
		case e.IsDir():
			if err := collectAgents(p, res); err != nil {
				return err
			}
		}
	}
	return nil
}

// collectAgents gathers the agent files of the session whose directory
// is sessionDir, and records as unreadable each directory under it that
// could not be listed. A directory with no agent files is not an error:
// most directories beside the session files are not sessions at all.
func collectAgents(sessionDir string, res *Result) error {
	files, unlisted, err := follow.AgentFiles(sessionDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	res.Files = append(res.Files, files...)
	res.Gaps.Unreadable = append(res.Gaps.Unreadable, unlisted...)
	return nil
}

// Register puts every file Walk found into the project's registry,
// and records with it what the walk could not cover, so the registry
// can answer for the walk afterwards.
func Register(r *follow.Registry, projectIDHash string, res Result) error {
	if err := r.RegisterAll(projectIDHash, res.Files, ""); err != nil {
		return err
	}
	return r.SetGaps(projectIDHash, res.Gaps)
}
