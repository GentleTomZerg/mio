package cli

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
)

func TestRuntimeRecoverCleanSystemAndInterruptedStop(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	clean := f.run(t, "recover")
	if clean.code != 0 {
		t.Fatalf("clean recover exit = %d; stdout=%q stderr=%q", clean.code, clean.stdout, clean.stderr)
	}
	if !strings.Contains(clean.stdout, "Nothing to recover") {
		t.Errorf("clean recover stdout = %q", clean.stdout)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "pending.json")); !os.IsNotExist(err) {
		t.Errorf("clean recover wrote pending.json: %v", err)
	}

	if start := f.run(t, "start"); start.code != 0 {
		t.Fatalf("start exit = %d; stderr=%q", start.code, start.stderr)
	}
	pid := f.waitForPIDFile(t)
	record, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	before := captureTree(t, f.configDir, f.stateDir)
	repeatedClean := f.run(t, "recover")
	if repeatedClean.code != 0 || !strings.Contains(repeatedClean.stdout, "Nothing to recover") {
		t.Fatalf("repeated clean recover code=%d stdout=%q stderr=%q", repeatedClean.code, repeatedClean.stdout, repeatedClean.stderr)
	}
	if after := captureTree(t, f.configDir, f.stateDir); !reflect.DeepEqual(before, after) {
		t.Errorf("clean recover on running system mutated files:\nbefore=%#v\nafter=%#v", before, after)
	}

	pending := state.Pending{
		Version:           state.Version,
		Operation:         "stop",
		Phase:             "stopping",
		WasRunning:        true,
		Previous:          record.Deployment.Generation,
		PreviousProvider:  record.Deployment.Provider,
		PreviousSelection: record.SelectedProvider,
		Instance:          record.Instance,
	}
	if err := state.SavePending(f.stateDir, pending); err != nil {
		t.Fatal(err)
	}
	clear := f.run(t, "recover")
	if clear.code != 0 {
		t.Fatalf("recover exit = %d; stdout=%q stderr=%q", clear.code, clear.stdout, clear.stderr)
	}
	if !strings.Contains(clear.stdout, "Recovered stop operation") || !strings.Contains(clear.stdout, "interrupted stop") {
		t.Errorf("recover stdout = %q", clear.stdout)
	}
	if _, err := platform.Inspect(pid); !errors.Is(err, platform.ErrProcessNotFound) {
		t.Errorf("recovered stop left process %d running: %v", pid, err)
	}
	updated, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Instance != nil {
		t.Errorf("instance after recover = %#v, want nil", updated.Instance)
	}
	if _, exists, err := state.LoadPending(f.stateDir); err != nil || exists {
		t.Errorf("pending exists=%v err=%v after recover", exists, err)
	}
	again := f.run(t, "recover")
	if again.code != 0 || !strings.Contains(again.stdout, "Nothing to recover") {
		t.Errorf("recover after resolution code=%d stdout=%q stderr=%q", again.code, again.stdout, again.stderr)
	}
}
