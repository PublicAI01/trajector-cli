package conformance

import (
	"path/filepath"

	"github.com/PublicAI01/trajector-cli/internal/batch"
)

// IndexOverlapCase is one set of index items, of which only the offset
// and the size are given, and whether two of them share a byte of the
// record stream.
type IndexOverlapCase struct {
	ID      string            `json:"id"`
	Overlap bool              `json:"overlap"`
	Items   []batch.IndexItem `json:"items"`
}

// LoadIndexOverlaps reads every index-overlap case under dir. A fixture
// set without that directory is an error, as in LoadRedaction.
func LoadIndexOverlaps(dir string) ([]IndexOverlapCase, error) {
	root := filepath.Join(dir, "index-overlap")
	groups, err := caseDirs(root)
	if err != nil {
		return nil, err
	}
	var cases []IndexOverlapCase
	for _, g := range groups {
		var file struct {
			Cases []IndexOverlapCase `json:"cases"`
		}
		if err := readJSON(filepath.Join(root, g, "cases.json"), &file); err != nil {
			return nil, err
		}
		cases = append(cases, file.Cases...)
	}
	return cases, nil
}
