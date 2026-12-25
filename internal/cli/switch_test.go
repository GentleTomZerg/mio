package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
)

func waitForPIDFileOtherThan(t *testing.T, f *runtimeFixture, oldPID int) int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		data, err := os.ReadFile(f.pidFile)
		if err == nil {
			if pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data))); parseErr == nil && pid > 0 && pid != oldPID {
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid file did not record a new process (old pid %d): %v", oldPID, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRuntimeProviderSwitchStoppedThenStart(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")

	switched := f.run(t, "provider", "switch", "travel")
	if switched.code != 0 {
		t.Fatalf("stopped switch exit = %d; stdout=%q stderr=%q", switched.code, switched.stdout, switched.stderr)
	}
	for _, want := range []string{"Selected provider travel", "generation 0000001", "stopped"} {
		if !strings.Contains(switched.stdout, want) {
			t.Errorf("switch stdout = %q, want %q", switched.stdout, want)
		}
	}
	if _, err := os.Stat(f.pidFile); !os.IsNotExist(err) {
		t.Errorf("stopped switch launched a process: %v", err)
	}
	record, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "travel" || record.Deployment == nil || record.Deployment.Provider != "travel" || record.Deployment.Generation != "0000001" || record.Instance != nil {
		t.Fatalf("state after stopped switch = %#v", record)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "pending.json")); !os.IsNotExist(err) {
		t.Errorf("pending.json exists after stopped switch: %v", err)
	}

	start := f.run(t, "start")
	if start.code != 0 {
		t.Fatalf("start after switch exit = %d; stdout=%q stderr=%q", start.code, start.stdout, start.stderr)
	}
	if !strings.Contains(start.stdout, "Started provider travel") || !strings.Contains(start.stdout, "generation 0000002") {
		t.Errorf("start stdout = %q, want rebuilt generation 0000002", start.stdout)
	}
	pid := f.waitForPIDFile(t)
	record, err = state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "travel" || record.Deployment == nil || record.Deployment.Provider != "travel" || record.Deployment.Generation != "0000002" || record.PreviousGeneration != "0000001" || record.Instance == nil || record.Instance.PID != pid {
		t.Errorf("state after start = %#v", record)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "generations", "0000001", "runtime.yaml")); err != nil {
		t.Errorf("previous generation missing: %v", err)
	}
	current := f.run(t, "provider", "current", "--json")
	if current.code != 0 {
		t.Fatalf("provider current exit = %d; stderr=%q", current.code, current.stderr)
	}
	var view providerCurrentView
	if err := json.Unmarshal([]byte(current.stdout), &view); err != nil {
		t.Fatalf("unmarshal current: %v\n%s", err, current.stdout)
	}
	if view.SelectedProvider != "travel" || view.DeployedProvider == nil || *view.DeployedProvider != "travel" {
		t.Errorf("provider current = %#v", view)
	}
	if res := f.run(t, "stop"); res.code != 0 {
		t.Fatalf("stop exit = %d; stderr=%q", res.code, res.stderr)
	}
}

func TestRuntimeProviderSwitchRunningEndToEnd(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	if res := f.run(t, "start"); res.code != 0 {
		t.Fatalf("start exit = %d; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	oldPID := f.waitForPIDFile(t)
	before, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if before.Deployment == nil || before.Deployment.Provider != "work" || before.Deployment.Generation != "0000001" {
		t.Fatalf("initial state = %#v", before)
	}

	switched := f.run(t, "provider", "switch", "travel")
	if switched.code != 0 {
		t.Fatalf("running switch exit = %d; stdout=%q stderr=%q", switched.code, switched.stdout, switched.stderr)
	}
	for _, want := range []string{"Switched provider travel", "generation 0000002"} {
		if !strings.Contains(switched.stdout, want) {
			t.Errorf("switch stdout = %q, want %q", switched.stdout, want)
		}
	}
	newPID := waitForPIDFileOtherThan(t, f, oldPID)
	if _, err := platform.Inspect(oldPID); !errors.Is(err, platform.ErrProcessNotFound) {
		t.Errorf("previous process still alive after switch: %v", err)
	}
	if _, err := platform.Inspect(newPID); err != nil {
		t.Errorf("candidate process not alive: %v", err)
	}
	record, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "travel" || record.Deployment == nil || record.Deployment.Provider != "travel" || record.Deployment.Generation != "0000002" || record.PreviousGeneration != "0000001" || record.Instance == nil || record.Instance.PID != newPID {
		t.Errorf("state after running switch = %#v", record)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "pending.json")); !os.IsNotExist(err) {
		t.Errorf("pending.json exists after running switch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "generations", "0000001", "runtime.yaml")); err != nil {
		t.Errorf("previous generation missing: %v", err)
	}
	current := f.run(t, "provider", "current", "--json")
	if current.code != 0 {
		t.Fatalf("provider current exit = %d; stderr=%q", current.code, current.stderr)
	}
	var view providerCurrentView
	if err := json.Unmarshal([]byte(current.stdout), &view); err != nil {
		t.Fatal(err)
	}
	if view.SelectedProvider != "travel" || view.DeployedProvider == nil || *view.DeployedProvider != "travel" {
		t.Errorf("provider current = %#v", view)
	}
	if res := f.run(t, "stop"); res.code != 0 {
		t.Fatalf("stop exit = %d; stderr=%q", res.code, res.stderr)
	}
}

func TestRuntimeProviderSwitchRunningPreparationFailureExitsOne(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	if res := f.run(t, "start"); res.code != 0 {
		t.Fatalf("start exit = %d; stderr=%q", res.code, res.stderr)
	}
	oldPID := f.waitForPIDFile(t)
	before, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.binary, []byte("#!/bin/sh\nexit 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	res := f.run(t, "provider", "switch", "travel")
	if res.code != 1 {
		t.Fatalf("failed switch exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	for _, want := range []string{"switch provider travel failed during preparation", "prepare provider travel", "validation", "previous provider work", "generation 0000001", "running unchanged"} {
		if !strings.Contains(res.stderr, want) {
			t.Errorf("stderr = %q, want to contain %q", res.stderr, want)
		}
	}
	if _, err := platform.Inspect(oldPID); err != nil {
		t.Errorf("preparation failure disturbed previous process: %v", err)
	}
	after, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Errorf("preparation failure mutated state:\nbefore=%#v\nafter=%#v", before, after)
	}
	entries, err := os.ReadDir(filepath.Join(f.stateDir, "generations"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "0000001" {
		t.Errorf("generations after preparation failure = %v", entries)
	}
	if res := f.run(t, "stop"); res.code != 0 {
		t.Fatalf("stop exit = %d; stderr=%q", res.code, res.stderr)
	}
}

func TestRuntimeProviderSwitchRunningActivationFailureLeavesPreviousStoppedAndExitsOne(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	if res := f.run(t, "start"); res.code != 0 {
		t.Fatalf("start exit = %d; stderr=%q", res.code, res.stderr)
	}
	oldPID := f.waitForPIDFile(t)

	script := "#!/bin/sh\n" + `
if [ "$1" = "-t" ]; then
  exit 0
fi
if grep -q 'travel:' "$4"; then
  exit 7
fi
printf '%s\n' "$@" > "` + f.argsFile + `"
echo $$ > "` + f.pidFile + `"
trap 'exit 0' TERM
while true; do sleep 0.05; done
`
	if err := os.WriteFile(f.binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	res := f.run(t, "provider", "switch", "travel")
	if res.code != 1 {
		t.Fatalf("failed activation exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	for _, want := range []string{"switch provider travel failed during activation", "launch provider travel", "previous provider work", "generation 0000001", "is stopped", "mio start"} {
		if !strings.Contains(res.stderr, want) {
			t.Errorf("stderr = %q, want to contain %q", res.stderr, want)
		}
	}
	if _, err := platform.Inspect(oldPID); !errors.Is(err, platform.ErrProcessNotFound) {
		t.Errorf("old process still alive after failed switch: %v", err)
	}
	if data, err := os.ReadFile(f.pidFile); err == nil {
		if strings.TrimSpace(string(data)) != strconv.Itoa(oldPID) {
			t.Errorf("failed activation launched another process: pid file = %q, old = %d", string(data), oldPID)
		}
	}
	record, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "work" || record.Deployment == nil || record.Deployment.Provider != "work" || record.Deployment.Generation != "0000001" || record.Instance != nil {
		t.Errorf("state after failed activation = %#v, want previous stopped", record)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "pending.json")); !os.IsNotExist(err) {
		t.Errorf("pending.json exists after failed activation: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(f.stateDir, "generations"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "0000001" {
		t.Errorf("generations after rollback = %v, want previous only", entries)
	}
	if res := f.run(t, "stop"); res.code != 0 {
		t.Fatalf("stop exit = %d; stderr=%q", res.code, res.stderr)
	}
}

func TestProviderSwitchUsageAndMissingProvider(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	for _, args := range [][]string{
		{"provider", "switch"},
		{"provider", "switch", "work", "extra"},
		{"provider", "switch", ""},
	} {
		res := f.run(t, args...)
		if res.code != 2 {
			t.Errorf("args %v exit = %d, want 2; stdout=%q stderr=%q", args, res.code, res.stdout, res.stderr)
		}
	}
	missing := f.run(t, "provider", "switch", "ghost")
	if missing.code != 1 {
		t.Fatalf("missing provider exit = %d, want 1; stdout=%q stderr=%q", missing.code, missing.stdout, missing.stderr)
	}
	for _, want := range []string{"ghost", "does not exist", "work", "travel"} {
		if !strings.Contains(missing.stderr, want) {
			t.Errorf("missing provider stderr = %q, want %q", missing.stderr, want)
		}
	}
}
