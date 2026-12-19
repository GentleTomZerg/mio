// Package state reads and writes mio's durable runtime state.
package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Version is the current durable record format version.
const Version = 1

// Deployment identifies a persisted runtime generation for one provider.
type Deployment struct {
	Provider   string `json:"provider"`
	Generation string `json:"generation,omitempty"`
}

// Instance records the identity evidence captured for a managed process.
type Instance struct {
	PID        int       `json:"pid"`
	StartedAt  time.Time `json:"started_at"`
	StartToken string    `json:"start_token,omitempty"`
	Executable string    `json:"executable,omitempty"`
	Arguments  []string  `json:"arguments,omitempty"`
	UID        int       `json:"uid,omitempty"`
}

// Record is the committed state persisted in state.json.
type Record struct {
	Version            int         `json:"version"`
	SelectedProvider   string      `json:"selected_provider"`
	Deployment         *Deployment `json:"deployment,omitempty"`
	PreviousGeneration string      `json:"previous_generation,omitempty"`
	Instance           *Instance   `json:"instance,omitempty"`
}

// Pending records durable intent for an operation that has not committed yet.
type Pending struct {
	Version           int       `json:"version,omitempty"`
	Operation         string    `json:"operation"`
	Phase             string    `json:"phase"`
	WasRunning        bool      `json:"was_running"`
	Previous          string    `json:"previous,omitempty"`
	PreviousProvider  string    `json:"previous_provider,omitempty"`
	PreviousSelection string    `json:"previous_selection,omitempty"`
	PreviousDNSOwned  bool      `json:"previous_dns_owned,omitempty"`
	Candidate         string    `json:"candidate,omitempty"`
	CandidateProvider string    `json:"candidate_provider,omitempty"`
	IntendedSelection string    `json:"intended_selection,omitempty"`
	Instance          *Instance `json:"instance,omitempty"`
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

// Save atomically replaces state.json with record.
func Save(stateDir string, record Record) error {
	if stateDir == "" {
		return fmt.Errorf("save state: state directory is empty")
	}
	if record.Version == 0 {
		record.Version = Version
	}
	data, err := marshalRecord(record)
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	if err := EnsurePrivateDir(stateDir); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(stateDir, "state.json"), data)
}

// LoadPending reads pending.json. The bool reports whether the file exists.
func LoadPending(stateDir string) (Pending, bool, error) {
	if stateDir == "" {
		return Pending{}, false, nil
	}
	path := filepath.Join(stateDir, "pending.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Pending{}, false, nil
		}
		return Pending{}, false, fmt.Errorf("read pending state %s: %w", path, err)
	}
	var pending Pending
	if err := json.Unmarshal(data, &pending); err != nil {
		return Pending{}, false, fmt.Errorf("parse pending state %s: %w", path, err)
	}
	return pending, true, nil
}

// SavePending atomically replaces pending.json with pending.
func SavePending(stateDir string, pending Pending) error {
	if stateDir == "" {
		return fmt.Errorf("save pending state: state directory is empty")
	}
	if pending.Version == 0 {
		pending.Version = Version
	}
	data, err := marshalRecord(pending)
	if err != nil {
		return fmt.Errorf("encode pending state: %w", err)
	}
	if err := EnsurePrivateDir(stateDir); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(stateDir, "pending.json"), data)
}

// ClearPending removes pending.json. A missing file is already clear.
func ClearPending(stateDir string) error {
	if stateDir == "" {
		return nil
	}
	path := filepath.Join(stateDir, "pending.json")
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("clear pending state %s: %w", path, err)
	}
	syncDir(stateDir)
	return nil
}

func marshalRecord(value any) ([]byte, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
