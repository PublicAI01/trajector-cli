package follow

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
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

func (r *Registry) keepCursor(e entryFile) error {
	data, err := keptForm(e)
	if err != nil {
		return err
	}
	if err := userdirs.EnsureOwnerDir(r.keptDir()); err != nil {
		return err
	}
	return fsatomic.WriteFile(r.keptPath(e.Path), data, 0o600)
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
