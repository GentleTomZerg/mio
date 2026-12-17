// Package state reads and writes mio's durable runtime state.
package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Deployment identifies a persisted runtime generation for one provider.
type Deployment struct {
	Provider string `json:"provider"`
}

// Record is the committed state persisted in state.json.
type Record struct {
	Version          int         `json:"version"`
	SelectedProvider string      `json:"selected_provider"`
	Deployment       *Deployment `json:"deployment,omitempty"`
}

// Load reads state.json from stateDir. A missing file is an empty record.
func Load(stateDir string) (Record, error) {
	if stateDir == "" {
		return Record{}, nil
	}
	path := filepath.Join(stateDir, "state.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Record{}, nil
		}
		return Record{}, fmt.Errorf("read state %s: %w", path, err)
	}
	var record Record
	if err := json.Unmarshal(data, &record); err != nil {
		return Record{}, fmt.Errorf("parse state %s: %w", path, err)
	}
	return record, nil
}
