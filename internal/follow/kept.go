package follow

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/envelope"
	"github.com/PublicAI01/trajector-cli/internal/fsatomic"
	"github.com/PublicAI01/trajector-cli/internal/userdirs"
)

// keptDirName must stay a name no project id hash spells: a directory
// of the registry root is never listed as a project.
const keptDirName = "cursors"

const keptFor = 30 * 24 * time.Hour

func (r *Registry) keptDir() string { return filepath.Join(r.dir, keptDirName) }

// cursorName names the cursor of path by what names a segment, never
// by the path.
func cursorName(path string) string {
	sessionID, file := identify(path)
	return digest(sessionID + "\x00" + file)
}

func (r *Registry) keptPath(path string) string {
	return filepath.Join(r.keptDir(), cursorName(path)+jsonExt)
}

// keptFromKey names the project whose entry left a kept cursor. No entry
// has a member of that name.
const keptFromKey = "kept_from"

// keepCursors keeps the cursors of projectIDHash's entries, and flushes
// none of them on its own: a prune or a disable keeps thousands at once.
// One that a power loss cuts short does not parse, and is no kept cursor.
// A cursor kept further on, by another entry of the same session file,
// is not replaced.
func (r *Registry) keepCursors(projectIDHash string, entries []entryFile) error {
	if len(entries) == 0 {
		return nil
	}
	if err := userdirs.EnsureOwnerDir(r.keptDir()); err != nil {
		return err
	}
	for _, e := range entries {
		if was, _, ok := r.keptCursor(e.Path); ok && was.NextSegment > e.NextSegment {
			continue
		}
		data, err := keptForm(projectIDHash, e)
		if err != nil {
			return err
		}
		if err := replaceUnflushed(r.keptPath(e.Path), data); err != nil {
			return err
		}
	}
	flushDir(r.keptDir())
	return nil
}

// replaceUnflushed names its staged file as fsatomic does, so the sweep
// of stale temporary files takes one left behind.
func replaceUnflushed(target string, data []byte) error {
	staged, err := os.CreateTemp(filepath.Dir(target), filepath.Base(target)+".tmp-*")
	if err != nil {
		return err
	}
	_, werr := staged.Write(data)
	if cerr := staged.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = fsatomic.Rename(staged.Name(), target, time.Second)
	}
	if werr != nil {
		_ = os.Remove(staged.Name())
	}
	return werr
}

// everyCursor is the cursor of every entry of projectIDHash this build
// reads, the furthest of each session file's.
func (r *Registry) everyCursor(projectIDHash string) []entryFile {
	dir := r.projectDir(projectIDHash)
	names, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	furthest := map[string]entryFile{}
	for _, name := range names {
		if name.IsDir() || filepath.Ext(name.Name()) != jsonExt {
			continue
		}
		e, err := readEntryFile(filepath.Join(dir, name.Name()))
		if err != nil || !e.readable() || e.Path == "" {
			continue
		}
		if was, ok := furthest[cursorName(e.Path)]; !ok || e.NextSegment > was.NextSegment {
			furthest[cursorName(e.Path)] = e
		}
	}
	return slices.Collect(maps.Values(furthest))
}

// keptForm leaves out what e noticed: its project file holds that
// already, and taking it up again would count it twice.
func keptForm(projectIDHash string, e entryFile) ([]byte, error) {
	e.Subpath, e.Signals = "", nil
	data, err := encode(e)
	if err != nil {
		return nil, err
	}
	var members map[string]jsontext.Value
	if err := json.Unmarshal(data, &members); err != nil {
		return nil, err
	}
	delete(members, "path")
	if members[keptFromKey], err = json.Marshal(projectIDHash); err != nil {
		return nil, err
	}
	return json.Marshal(members, json.Deterministic(true))
}

// keptCursor is the cursor kept for path, and the project that kept it.
func (r *Registry) keptCursor(path string) (e entryFile, from string, ok bool) {
	data, err := fsatomic.ReadFile(r.keptPath(path))
	var members map[string]jsontext.Value
	if err != nil || json.Unmarshal(data, &members) != nil {
		return entryFile{}, "", false
	}
	_ = json.Unmarshal(members[keptFromKey], &from)
	delete(members, keptFromKey)
	if data, err = json.Marshal(members); err != nil || json.Unmarshal(data, &e) != nil {
		return entryFile{}, "", false
	}
	e.Path = path
	return e, from, true
}

// fromItsEnd is c as a project other than the one it came from takes
// it up. The segment index and the message ids consumed go on, and
// reading starts at the end of the file as it is now, after its last
// complete line: what lies before was written where the other project
// followed the session, and none of it is read here. ok is false when
// the file cannot be observed; then no end is known, and nothing is
// made from c.
func (c entryFile) fromItsEnd() (entryFile, bool) {
	st, err := StatFile(c.Path)
	if err != nil || !st.Exists {
		return entryFile{}, false
	}
	if c.Bound != nil {
		c.NextSegment = max(c.NextSegment, c.Bound.Segment+1)
	}
	c.Bound, c.BeforeRewrite, c.Outside = nil, nil, false
	if strings.HasSuffix(c.Path, metaExt) {
		res, err := readMeta(ReadResult{File: c.File}, st, envelope.Capture{}, true)
		if err != nil || res.Reaction == Vanished {
			return entryFile{}, false
		}
		c.File = res.File
		return c, true
	}
	end, err := lastLineEnd(c.Path, st.Size)
	if err != nil {
		return entryFile{}, false
	}
	c.Inode, c.Size, c.Offset = st.Inode, st.Size, end
	return c, true
}

// lastLineEnd is the offset just past the last line feed in the first
// size bytes of path, and 0 when they hold none.
func lastLineEnd(path string, size int64) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	buf := make([]byte, 64<<10)
	for end := size; end > 0; {
		start := max(end-int64(len(buf)), 0)
		chunk := buf[:end-start]
		if _, err := f.ReadAt(chunk, start); err != nil {
			return 0, err
		}
		if i := bytes.LastIndexByte(chunk, '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		end = start
	}
	return 0, nil
}

func (r *Registry) dropKeptCursor(path string) {
	_ = os.Remove(r.keptPath(path))
}

func (r *Registry) dropStaleCursors(now time.Time) {
	dir := r.keptDir()
	names, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, name := range names {
		info, err := name.Info()
		if err != nil || name.IsDir() {
			continue
		}
		stale := fsatomic.StaleTempName(name.Name(), info.ModTime()) ||
			filepath.Ext(name.Name()) == jsonExt && now.Sub(info.ModTime()) >= keptFor
		if stale {
			_ = os.Remove(filepath.Join(dir, name.Name()))
		}
	}
}
