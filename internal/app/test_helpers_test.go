package app

import (
	"errors"
	"os"
	"testing"

	"github.com/GentleTomZerg/mio/internal/state"
)

func writePending(t *testing.T, f *appFixture, pending state.Pending) {
	t.Helper()
	if pending.Version == 0 {
		pending.Version = state.Version
	}
	if err := state.SavePending(f.paths.StateDir, pending); err != nil {
		t.Fatal(err)
	}
}

func saveRecord(t *testing.T, f *appFixture, record state.Record) {
	t.Helper()
	if record.Version == 0 {
		record.Version = state.Version
	}
	if err := state.Save(f.paths.StateDir, record); err != nil {
		t.Fatal(err)
	}
}

func allocateDummyGeneration(t *testing.T, f *appFixture) string {
	t.Helper()
	id, _, err := state.AllocateGeneration(f.paths.StateDir, []byte(appBaseYAML))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func readRuntimeExists(t *testing.T, f *appFixture, generation string) bool {
	t.Helper()
	_, err := state.ReadRuntime(f.paths.StateDir, generation)
	if err == nil {
		return true
	}
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	t.Fatal(err)
	return false
}
