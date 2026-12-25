package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
)

func TestRuntimeRestartRunningOrdinaryTemporaryAndStopped(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	start := f.run(t, "start")
	if start.code != 0 {
		t.Fatalf("start exit = %d; stdout=%q stderr=%q", start.code, start.stdout, start.stderr)
	}
	pid := f.waitForPIDFile(t)

	// Ordinary restart replaces the running process with a fresh generation.
	restarted := f.run(t, "restart")
	if restarted.code != 0 {
		t.Fatalf("restart exit = %d; stdout=%q stderr=%q", restarted.code, restarted.stdout, restarted.stderr)
	}
	if !strings.Contains(restarted.stdout, "Restarted provider work") || !strings.Contains(restarted.stdout, "generation 0000002") {
		t.Errorf("restart stdout = %q", restarted.stdout)
	}
	newPID := waitForPIDFileOtherThan(t, f, pid)
	if _, err := platform.Inspect(pid); !errors.Is(err, platform.ErrProcessNotFound) {
		t.Errorf("previous process still alive after restart: %v", err)
	}
	if _, err := platform.Inspect(newPID); err != nil {
		t.Errorf("restarted process not alive: %v", err)
	}
	record, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "work" || record.Deployment == nil || record.Deployment.Provider != "work" || record.Deployment.Generation != "0000002" || record.PreviousGeneration != "0000001" || record.Instance == nil || record.Instance.PID != newPID {
		t.Errorf("state after ordinary restart = %#v", record)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "pending.json")); !os.IsNotExist(err) {
		t.Errorf("pending.json exists after restart: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "generations", "0000001", "runtime.yaml")); err != nil {
		t.Errorf("previous generation missing after restart: %v", err)
	}

	// Explicit provider restart is temporary and leaves persisted selection.
	temporary := f.run(t, "restart", "--provider", "travel")
	if temporary.code != 0 {
		t.Fatalf("temporary restart exit = %d; stdout=%q stderr=%q", temporary.code, temporary.stdout, temporary.stderr)
	}
	if !strings.Contains(temporary.stdout, "Restarted provider travel") || !strings.Contains(temporary.stdout, "generation 0000003") {
		t.Errorf("temporary restart stdout = %q", temporary.stdout)
	}
	tempPID := waitForPIDFileOtherThan(t, f, newPID)
	if _, err := platform.Inspect(newPID); !errors.Is(err, platform.ErrProcessNotFound) {
		t.Errorf("previous process still alive after temporary restart: %v", err)
	}
	if _, err := platform.Inspect(tempPID); err != nil {
		t.Errorf("temporary restart process not alive: %v", err)
	}
	record, err = state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "work" || record.Deployment == nil || record.Deployment.Provider != "travel" || record.Deployment.Generation != "0000003" || record.PreviousGeneration != "0000002" || record.Instance == nil || record.Instance.PID != tempPID {
		t.Errorf("state after temporary restart = %#v", record)
	}

	// Ordinary restart resolves persisted work and replaces temporary travel.
	ordinary := f.run(t, "restart")
	if ordinary.code != 0 {
		t.Fatalf("ordinary restart after temporary exit = %d; stdout=%q stderr=%q", ordinary.code, ordinary.stdout, ordinary.stderr)
	}
	if !strings.Contains(ordinary.stdout, "Restarted provider work") || !strings.Contains(ordinary.stdout, "generation 0000004") {
		t.Errorf("ordinary restart stdout = %q", ordinary.stdout)
	}
	ordinaryPID := waitForPIDFileOtherThan(t, f, tempPID)
	if _, err := platform.Inspect(tempPID); !errors.Is(err, platform.ErrProcessNotFound) {
		t.Errorf("temporary process still alive after ordinary restart: %v", err)
	}
	if _, err := platform.Inspect(ordinaryPID); err != nil {
		t.Errorf("ordinary restart process not alive: %v", err)
	}
	record, err = state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "work" || record.Deployment == nil || record.Deployment.Provider != "work" || record.Deployment.Generation != "0000004" || record.PreviousGeneration != "0000003" || record.Instance == nil || record.Instance.PID != ordinaryPID {
		t.Errorf("state after ordinary restart = %#v", record)
	}
	currentJSON := f.run(t, "provider", "current", "--json")
	if currentJSON.code != 0 {
		t.Fatalf("provider current exit = %d; stderr=%q", currentJSON.code, currentJSON.stderr)
	}
	var view providerCurrentView
	if err := json.Unmarshal([]byte(currentJSON.stdout), &view); err != nil {
		t.Fatal(err)
	}
	if view.SelectedProvider != "work" || view.DeployedProvider == nil || *view.DeployedProvider != "work" {
		t.Errorf("provider current = %#v", view)
	}

	if res := f.run(t, "stop"); res.code != 0 {
		t.Fatalf("stop exit = %d; stderr=%q", res.code, res.stderr)
	}

	// Restart from stopped starts a fresh generation and keeps selection.
	fromStopped := f.run(t, "restart")
	if fromStopped.code != 0 {
		t.Fatalf("restart from stopped exit = %d; stdout=%q stderr=%q", fromStopped.code, fromStopped.stdout, fromStopped.stderr)
	}
	if !strings.Contains(fromStopped.stdout, "Restarted provider work") || !strings.Contains(fromStopped.stdout, "generation 0000005") {
		t.Errorf("restart from stopped stdout = %q", fromStopped.stdout)
	}
	stoppedPID := waitForPIDFileOtherThan(t, f, ordinaryPID)
	record, err = state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "work" || record.Deployment == nil || record.Deployment.Provider != "work" || record.Deployment.Generation != "0000005" || record.PreviousGeneration != "0000004" || record.Instance == nil || record.Instance.PID != stoppedPID {
		t.Errorf("state after restart from stopped = %#v", record)
	}
	if res := f.run(t, "stop"); res.code != 0 {
		t.Fatalf("final stop exit = %d; stderr=%q", res.code, res.stderr)
	}
}

func TestRuntimeRestartFromStoppedWithTemporaryProviderPreservesSelection(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	f.writeState(t, state.Record{Version: state.Version, SelectedProvider: "work"})

	res := f.run(t, "restart", "--provider", "travel")
	if res.code != 0 {
		t.Fatalf("temporary restart from stopped exit = %d; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stdout, "Restarted provider travel") || !strings.Contains(res.stdout, "generation 0000001") {
		t.Errorf("stdout = %q", res.stdout)
	}
	pid := f.waitForPIDFile(t)
	if _, err := platform.Inspect(pid); err != nil {
		t.Errorf("temporary restart process not alive: %v", err)
	}
	record, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "work" || record.Deployment == nil || record.Deployment.Provider != "travel" || record.Deployment.Generation != "0000001" || record.Instance == nil || record.Instance.PID != pid {
		t.Errorf("state after temporary restart from stopped = %#v", record)
	}
	if res := f.run(t, "stop"); res.code != 0 {
		t.Fatalf("stop exit = %d; stderr=%q", res.code, res.stderr)
	}
}

func TestRuntimeRestartPreparationFailureLeavesRunningProcess(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	if start := f.run(t, "start"); start.code != 0 {
		t.Fatalf("start exit = %d; stderr=%q", start.code, start.stderr)
	}
	oldPID := f.waitForPIDFile(t)
	before, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.binary, []byte("#!/bin/sh\nexit 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	res := f.run(t, "restart", "--provider", "travel")
	if res.code != 1 {
		t.Fatalf("failed restart exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	for _, want := range []string{"restart provider travel failed during preparation", "prepare provider travel", "validation", "previous provider work", "generation 0000001", "running unchanged"} {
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
	if _, err := os.Stat(filepath.Join(f.stateDir, "pending.json")); !os.IsNotExist(err) {
		t.Errorf("pending.json exists after preparation failure: %v", err)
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

func TestRuntimeRestartActivationFailureLeavesPreviousStoppedAndExitsOne(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	if start := f.run(t, "start"); start.code != 0 {
		t.Fatalf("start exit = %d; stderr=%q", start.code, start.stderr)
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

	res := f.run(t, "restart", "--provider", "travel")
	if res.code != 1 {
		t.Fatalf("failed restart exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	for _, want := range []string{"restart provider travel failed during activation", "launch provider travel", "previous provider work", "generation 0000001", "is stopped", "mio start"} {
		if !strings.Contains(res.stderr, want) {
			t.Errorf("stderr = %q, want to contain %q", res.stderr, want)
		}
	}
	if _, err := platform.Inspect(oldPID); !errors.Is(err, platform.ErrProcessNotFound) {
		t.Errorf("old process still alive after failed restart: %v", err)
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

func TestRuntimeRestartFromStoppedFailureLeavesStopped(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	f.writeState(t, state.Record{Version: state.Version, SelectedProvider: "work"})
	f.controller.mu.Lock()
	f.controller.providerProxies = map[string]int{"work": 0, "travel": 0}
	f.controller.mu.Unlock()

	res := f.run(t, "restart")
	if res.code != 1 {
		t.Fatalf("failed restart exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	for _, want := range []string{"restart provider work failed during activation", "startup readiness failed for provider work", "candidate stopped and managed DNS restored", "no deployment is running", "mio start"} {
		if !strings.Contains(res.stderr, want) {
			t.Errorf("stderr = %q, want to contain %q", res.stderr, want)
		}
	}
	record, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.Deployment != nil || record.Instance != nil || record.SelectedProvider != "work" {
		t.Errorf("state after failed restart from stopped = %#v", record)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "pending.json")); !os.IsNotExist(err) {
		t.Errorf("pending.json exists after failed restart: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(f.stateDir, "generations"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("failed restart left generations: %v", entries)
	}
	if _, err := os.Stat(f.pidFile); err == nil {
		if _, inspectErr := platform.Inspect(pidFromFile(t, f)); !errors.Is(inspectErr, platform.ErrProcessNotFound) {
			t.Errorf("failed restart left candidate process running: %v", inspectErr)
		}
	}
}

func TestRuntimeRestartForeignProcessNeverSignaled(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	if start := f.run(t, "start"); start.code != 0 {
		t.Fatalf("start exit = %d; stderr=%q", start.code, start.stderr)
	}
	record, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ownedPID := record.Instance.PID

	foreign := exec.Command("sh", "-c", "sleep 30")
	if err := foreign.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = foreign.Process.Kill()
		_, _ = foreign.Process.Wait()
	})
	foreignPID := foreign.Process.Pid

	tampered := record
	copied := *record.Instance
	copied.PID = foreignPID
	tampered.Instance = &copied
	if err := state.Save(f.stateDir, tampered); err != nil {
		t.Fatal(err)
	}

	res := f.run(t, "restart")
	if res.code != 1 {
		t.Fatalf("foreign restart exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stderr, "process conflict") || !strings.Contains(res.stderr, "identity") {
		t.Errorf("foreign restart stderr = %q", res.stderr)
	}
	if _, err := platform.Inspect(foreignPID); err != nil {
		t.Errorf("foreign process was signaled: %v", err)
	}
	if _, err := platform.Inspect(ownedPID); err != nil {
		t.Errorf("owned process was signaled on identity mismatch: %v", err)
	}

	if err := state.Save(f.stateDir, record); err != nil {
		t.Fatal(err)
	}
	if res := f.run(t, "stop"); res.code != 0 {
		t.Fatalf("restored stop exit = %d; stderr=%q", res.code, res.stderr)
	}
}

func TestRestartUsageAndMissingProvider(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	for _, args := range [][]string{
		{"restart", "extra"},
		{"restart", "--provider"},
		{"restart", "--provider", ""},
		{"restart", "--bogus"},
	} {
		res := f.run(t, args...)
		if res.code != 2 {
			t.Errorf("args %v exit = %d, want 2; stdout=%q stderr=%q", args, res.code, res.stdout, res.stderr)
		}
	}
	missing := f.run(t, "restart", "--provider", "ghost")
	if missing.code != 1 {
		t.Fatalf("missing provider exit = %d, want 1; stdout=%q stderr=%q", missing.code, missing.stdout, missing.stderr)
	}
	for _, want := range []string{"ghost", "does not exist", "work", "travel"} {
		if !strings.Contains(missing.stderr, want) {
			t.Errorf("missing provider stderr = %q, want %q", missing.stderr, want)
		}
	}
}

func pidFromFile(t *testing.T, f *runtimeFixture) int {
	t.Helper()
	data, err := os.ReadFile(f.pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}
