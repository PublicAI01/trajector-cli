package follow

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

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

// keepCursors flushes none of the cursors it keeps on its own: a prune
// or a disable keeps thousands at once. One that a power loss cuts short
// does not parse, and is no kept cursor.
func (r *Registry) keepCursors(entries []entryFile) error {
	if len(entries) == 0 {
		return nil
	}
	if err := userdirs.EnsureOwnerDir(r.keptDir()); err != nil {
		return err
	}
	for _, e := range entries {
		data, err := keptForm(e)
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
func keptForm(e entryFile) ([]byte, error) {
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
	return json.Marshal(members, json.Deterministic(true))
}

func (r *Registry) keptCursor(path string) (e entryFile, ok bool) {
	data, err := fsatomic.ReadFile(r.keptPath(path))
	if err != nil || json.Unmarshal(data, &e) != nil {
		return entryFile{}, false
	}
	e.Path = path
	return e, true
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
