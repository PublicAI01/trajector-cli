package follow

import (
	"crypto/rand"
	"os"
	"path/filepath"

	"github.com/PublicAI01/trajector-cli/internal/fsatomic"
)

const unfinishedName = "reading.unfinished"

func (r *Registry) unfinishedPath(projectIDHash string) string {
	return filepath.Join(r.projectDir(projectIDHash), unfinishedName)
}

// markUnfinished records that a reading of projectIDHash stopped
// because the store had no room. Every mark is a new token, so a
// reading that began before it cannot take it away. A project
// directory that is gone is not made again.
func (r *Registry) markUnfinished(projectIDHash string) error {
	return fsatomic.WriteFile(r.unfinishedPath(projectIDHash), []byte(rand.Text()), 0o600)
}

// unfinishedMark is the token of projectIDHash's unfinished mark. ok is
// false when the project has none.
func (r *Registry) unfinishedMark(projectIDHash string) (token string, ok bool) {
	if checkProjectIDHash(projectIDHash) != nil {
		return "", false
	}
	data, err := fsatomic.ReadFile(r.unfinishedPath(projectIDHash))
	if err != nil {
		return "", false
	}
	return string(data), true
}

// ReadThrough records that a reading of every file Contents listed
// with token went to its end. The mark goes unless another token has
// replaced it since.
func (r *Registry) ReadThrough(projectIDHash, token string) error {
	if now, ok := r.unfinishedMark(projectIDHash); !ok || now != token {
		return nil
	}
	err := os.Remove(r.unfinishedPath(projectIDHash))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
