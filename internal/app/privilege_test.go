package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
	"github.com/GentleTomZerg/mio/internal/subscription"
)

const appTunBaseYAML = `
mixed-port: 7890
bind-address: 127.0.0.1
external-controller: 127.0.0.1:9090
secret: controller-secret
proxy-providers: {}
tun:
  enable: true
rules:
  - MATCH,DIRECT
`

func newTunAppFixture(t *testing.T) *appFixture {
	t.Helper()
	f := newAppFixture(t, switchProvidersYAML, appTunBaseYAML)
	f.subs.snapshot = subscription.Snapshot{
		Path:    f.cachePath,
		Exists:  true,
		ModTime: f.now,
		Node:    parseAppNode(t, "proxies: []\n"),
	}
	if err := state.Save(f.paths.StateDir, state.Record{Version: state.Version, SelectedProvider: "work"}); err != nil {
		t.Fatal(err)
	}
	return f
}

func rootInstance(path string) mihomo.Instance {
	return mihomo.Instance{
		PID:        42000,
		StartedAt:  time.Unix(1700000000, 0).UTC(),
		StartToken: "root-token",
		Executable: "/stub/mihomo",
		Arguments:  []string{"-f", path},
		UID:        0,
	}
}

func hasCheck(checks []health.CheckResult, name string) (health.CheckResult, bool) {
	for _, check := range checks {
		if check.Name == name {
			return check, true
		}
	}
	return health.CheckResult{}, false
}

func TestStartWithTUNAuthenticatesAndLaunchesElevated(t *testing.T) {
	f := newTunAppFixture(t)
	var gotRequirements config.RuntimeRequirements
	f.tunCheck = func(_ context.Context, requirements config.RuntimeRequirements, _ string) error {
		gotRequirements = requirements
		return nil
	}
	f.process.inst = mihomo.Instance{
		PID:        42001,
		StartedAt:  time.Unix(1700000000, 0).UTC(),
		StartToken: "root-token",
		Executable: "/stub/mihomo",
		Arguments:  []string{"-f", "runtime.yaml"},
		UID:        0,
	}

	result, err := f.app().StartDetailed(context.Background(), StartOptions{})
	if err != nil {
		t.Fatalf("StartDetailed() error = %v", err)
	}
	if f.process.authenticateCalls != 1 {
		t.Errorf("authenticate calls = %d, want 1", f.process.authenticateCalls)
	}
	if len(f.process.launchOptions) != 1 || !f.process.launchOptions[0].Elevated {
		t.Errorf("launch options = %#v, want Elevated", f.process.launchOptions)
	}
	if !gotRequirements.TUN || gotRequirements.TUNInet4Address != "198.18.0.1" {
		t.Errorf("tun requirements = %#v", gotRequirements)
	}
	check, ok := hasCheck(result.Checks, "tun")
	if !ok || check.Status != health.StatusPass {
		t.Errorf("tun check = %#v, found=%v", check, ok)
	}
	record, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.Deployment == nil || record.Deployment.Provider != "work" || record.Instance == nil || record.Instance.UID != 0 {
		t.Errorf("record = %#v, want committed root instance", record)
	}
}

func TestStartWithoutTUNRemainsUnprivileged(t *testing.T) {
	f := newSwitchFixture(t)
	saveRecord(t, f, state.Record{Version: state.Version, SelectedProvider: "work"})
	f.process.inst = newSwitchInstance(f, "runtime.yaml")

	result, err := f.app().StartDetailed(context.Background(), StartOptions{})
	if err != nil {
		t.Fatalf("StartDetailed() error = %v", err)
	}
	if f.process.authenticateCalls != 0 {
		t.Errorf("authenticate calls = %d, want 0", f.process.authenticateCalls)
	}
	if len(f.process.launchOptions) != 1 || f.process.launchOptions[0].Elevated {
		t.Errorf("launch options = %#v, want non-elevated", f.process.launchOptions)
	}
	if _, ok := hasCheck(result.Checks, "tun"); ok {
		t.Errorf("non-TUN start reported tun check: %#v", result.Checks)
	}
}

func TestStartTUNFailureIsCriticalAndStopsCandidate(t *testing.T) {
	f := newTunAppFixture(t)
	f.tunCheck = func(context.Context, config.RuntimeRequirements, string) error {
		return errors.New("TUN startup failed: configure tun interface: operation not permitted")
	}
	f.process.inst = mihomo.Instance{
		PID:        42002,
		StartedAt:  time.Unix(1700000000, 0).UTC(),
		StartToken: "root-token",
		Executable: "/stub/mihomo",
		Arguments:  []string{"-f", "runtime.yaml"},
		UID:        0,
	}

	_, err := f.app().StartDetailed(context.Background(), StartOptions{})
	if err == nil {
		t.Fatal("StartDetailed() expected TUN failure")
	}
	for _, want := range []string{"tun", "operation not permitted"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want %q", err, want)
		}
	}
	if f.process.stopCalls != 1 {
		t.Errorf("stop calls = %d, want candidate stopped once", f.process.stopCalls)
	}
	record, loadErr := state.Load(f.paths.StateDir)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if record.Deployment != nil || record.Instance != nil {
		t.Errorf("state committed despite TUN failure: %#v", record)
	}
	if _, exists, pendingErr := state.LoadPending(f.paths.StateDir); pendingErr != nil || exists {
		t.Errorf("pending exists=%v err=%v, want cleared", exists, pendingErr)
	}
}

func TestStartTUNAuthenticationFailureLeavesNoProcess(t *testing.T) {
	f := newTunAppFixture(t)
	f.process.authenticateErr = errors.New("authorization cancelled")

	_, err := f.app().StartDetailed(context.Background(), StartOptions{})
	if err == nil || !strings.Contains(err.Error(), "authenticate elevation") {
		t.Fatalf("StartDetailed() error = %v, want authentication failure", err)
	}
	if f.process.launchCalls != 0 || f.process.stopCalls != 0 {
		t.Errorf("process calls launch=%d stop=%d, want 0/0", f.process.launchCalls, f.process.stopCalls)
	}
	record, loadErr := state.Load(f.paths.StateDir)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if record.Deployment != nil || record.Instance != nil {
		t.Errorf("state mutated on authentication failure: %#v", record)
	}
	if _, exists, pendingErr := state.LoadPending(f.paths.StateDir); pendingErr != nil || exists {
		t.Errorf("pending exists=%v err=%v, want cleared", exists, pendingErr)
	}
}

func TestSwitchAuthenticatesBeforeStoppingRunningDeployment(t *testing.T) {
	f := newTunAppFixture(t)
	saveRecord(t, f, state.Record{Version: state.Version, SelectedProvider: "work"})
	_, inst := saveRunningWork(t, f)
	inst.UID = 0
	record, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	record.Instance = instanceToState(inst)
	saveRecord(t, f, record)
	f.process.authenticateHook = func(context.Context) error {
		if f.process.stopCalls != 0 {
			t.Errorf("authenticate called after stopping previous process")
		}
		return errors.New("authorization cancelled")
	}

	_, err = f.app().SwitchDetailed(context.Background(), "travel")
	if err == nil || !strings.Contains(err.Error(), "authorization cancelled") {
		t.Fatalf("SwitchDetailed() error = %v, want cancelled authorization", err)
	}
	if f.process.stopCalls != 0 || f.process.launchCalls != 0 {
		t.Errorf("process calls stop=%d launch=%d, want 0/0", f.process.stopCalls, f.process.launchCalls)
	}
	after, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if after.Deployment == nil || after.Deployment.Provider != "work" || after.Deployment.Generation != record.Deployment.Generation {
		t.Errorf("previous deployment changed: %#v", after.Deployment)
	}
	if _, exists, pendingErr := state.LoadPending(f.paths.StateDir); pendingErr != nil || exists {
		t.Errorf("pending exists=%v err=%v, want cleared", exists, pendingErr)
	}
}

func TestStoppedSwitchWithTUNDoesNotRequireElevation(t *testing.T) {
	f := newTunAppFixture(t)
	result, err := f.app().SwitchDetailed(context.Background(), "travel")
	if err != nil {
		t.Fatalf("SwitchDetailed() error = %v", err)
	}
	if f.process.authenticateCalls != 0 {
		t.Errorf("authenticate calls = %d, want 0 for stopped switch", f.process.authenticateCalls)
	}
	if f.process.launchCalls != 0 || f.process.stopCalls != 0 {
		t.Errorf("process calls launch=%d stop=%d, want 0/0", f.process.launchCalls, f.process.stopCalls)
	}
	record, loadErr := state.Load(f.paths.StateDir)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if record.SelectedProvider != "travel" || record.Deployment == nil || record.Deployment.Provider != "travel" {
		t.Errorf("record = %#v, want stopped switch committed", record)
	}
	if result.Running {
		t.Errorf("SwitchDetailed().Running = true, want false")
	}
}

func TestStopPrivilegedInstanceAuthenticatesBeforePersistingIntent(t *testing.T) {
	f := newSwitchFixture(t)
	generation, runtimePath, err := state.AllocateGeneration(f.paths.StateDir, []byte(appBaseYAML))
	if err != nil {
		t.Fatal(err)
	}
	inst := rootInstance(runtimePath)
	saveRecord(t, f, state.Record{
		Version:          state.Version,
		SelectedProvider: "work",
		Deployment:       &state.Deployment{Provider: "work", Generation: generation},
		Instance:         instanceToState(inst),
	})
	f.process.authenticateErr = errors.New("authorization cancelled")

	_, err = f.app().StopDetailed(context.Background())
	if err == nil || !strings.Contains(err.Error(), "authenticate elevation") || !strings.Contains(err.Error(), "mio doctor") {
		t.Fatalf("StopDetailed() error = %v, want actionable authentication failure", err)
	}
	if f.process.stopCalls != 0 {
		t.Errorf("stop calls = %d, want 0", f.process.stopCalls)
	}
	if _, exists, pendingErr := state.LoadPending(f.paths.StateDir); pendingErr != nil || exists {
		t.Errorf("pending exists=%v err=%v, want no stop intent persisted", exists, pendingErr)
	}
	record, loadErr := state.Load(f.paths.StateDir)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if record.Instance == nil || record.Instance.PID != inst.PID {
		t.Errorf("instance evidence cleared on failed stop: %#v", record)
	}
}

func TestStopStopsPrivilegedCandidateFromInterruptedLaunch(t *testing.T) {
	f := newTunAppFixture(t)
	candidate, runtimePath, err := state.AllocateGeneration(f.paths.StateDir, []byte(appTunBaseYAML))
	if err != nil {
		t.Fatal(err)
	}
	writePending(t, f, state.Pending{
		Version:           state.Version,
		Operation:         operationStart,
		Phase:             "launching",
		Candidate:         candidate,
		CandidateProvider: "work",
		IntendedSelection: "",
	})
	root := rootInstance(runtimePath)
	f.process.locateHook = func(_ context.Context, path string) ([]mihomo.Instance, error) {
		if path == runtimePath {
			return []mihomo.Instance{root}, nil
		}
		return nil, nil
	}
	f.process.checkHook = func(inst mihomo.Instance) (platform.ProcessIdentity, error) {
		if inst.PID != root.PID || inst.StartToken != root.StartToken {
			return platform.ProcessIdentity{}, mihomo.ErrProcessExited
		}
		return platform.ProcessIdentity{PID: inst.PID, StartedAt: inst.StartedAt, StartToken: inst.StartToken, Executable: inst.Executable, Arguments: inst.Arguments, UID: inst.UID}, nil
	}
	result, err := f.app().StopDetailed(context.Background())
	if err != nil {
		t.Fatalf("StopDetailed() error = %v", err)
	}
	if result.AlreadyStopped {
		t.Errorf("StopDetailed() result = %#v, want stopped candidate", result)
	}
	if f.process.stopCalls != 1 {
		t.Fatalf("stop calls = %d, want 1", f.process.stopCalls)
	}
	if f.process.stopped[0].UID != 0 || f.process.stopped[0].PID != root.PID {
		t.Errorf("stopped = %#v, want privileged candidate %d", f.process.stopped[0], root.PID)
	}
	if _, exists, pendingErr := state.LoadPending(f.paths.StateDir); pendingErr != nil || exists {
		t.Errorf("pending exists=%v err=%v, want cleared", exists, pendingErr)
	}
	if readRuntimeExists(t, f, candidate) {
		t.Errorf("candidate generation %s retained after stop cleanup", candidate)
	}
}

func TestSwitchFailureStopsCandidateAndDoesNotRelaunchPrevious(t *testing.T) {
	f := newTunAppFixture(t)
	generation, runtimePath, err := state.AllocateGeneration(f.paths.StateDir, []byte(appTunBaseYAML))
	if err != nil {
		t.Fatal(err)
	}
	old := rootInstance(runtimePath)
	saveRecord(t, f, state.Record{
		Version:          state.Version,
		SelectedProvider: "work",
		Deployment:       &state.Deployment{Provider: "work", Generation: generation},
		Instance:         instanceToState(old),
	})
	f.process.launchHook = func(_ context.Context, path string) (mihomo.Instance, error) {
		inst := rootInstance(path)
		inst.PID = 43000 + f.process.launchCalls
		inst.StartToken = "launch-" + path
		return inst, nil
	}
	f.process.checkHook = func(inst mihomo.Instance) (platform.ProcessIdentity, error) {
		return platform.ProcessIdentity{
			PID:        inst.PID,
			StartedAt:  inst.StartedAt,
			StartToken: inst.StartToken,
			Executable: inst.Executable,
			Arguments:  inst.Arguments,
			UID:        inst.UID,
		}, nil
	}
	f.tunCheck = func(context.Context, config.RuntimeRequirements, string) error { return nil }
	f.healthCheck = failProviderHealth("travel")

	_, err = f.app().SwitchDetailed(context.Background(), "travel")
	if err == nil || !strings.Contains(err.Error(), "is stopped") || !strings.Contains(err.Error(), "mio start") {
		t.Fatalf("SwitchDetailed() error = %v, want stopped previous outcome", err)
	}
	if f.process.authenticateCalls != 1 {
		t.Errorf("authenticate calls = %d, want 1 preflight", f.process.authenticateCalls)
	}
	if len(f.process.launchOptions) != 1 {
		t.Fatalf("launch options = %#v, want only candidate launch", f.process.launchOptions)
	}
	if !f.process.launchOptions[0].Elevated {
		t.Errorf("launch options = %#v, want Elevated", f.process.launchOptions[0])
	}
	if len(f.process.stopped) != 2 {
		t.Fatalf("stopped = %#v, want old previous and failed candidate stopped", f.process.stopped)
	}
	record, loadErr := state.Load(f.paths.StateDir)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if record.Deployment == nil || record.Deployment.Provider != "work" || record.Deployment.Generation != generation {
		t.Errorf("record deployment = %#v, want unchanged work generation %s", record.Deployment, generation)
	}
	if record.Instance != nil {
		t.Errorf("record instance = %#v, want cleared stopped baseline", record.Instance)
	}
	if _, exists, pendingErr := state.LoadPending(f.paths.StateDir); pendingErr != nil || exists {
		t.Errorf("pending exists=%v err=%v, want cleared", exists, pendingErr)
	}
}

func TestStatusReportsActiveTUNFailure(t *testing.T) {
	f := newTunAppFixture(t)
	generation, runtimePath, err := state.AllocateGeneration(f.paths.StateDir, []byte(appTunBaseYAML))
	if err != nil {
		t.Fatal(err)
	}
	inst := rootInstance(runtimePath)
	saveRecord(t, f, state.Record{
		Version:          state.Version,
		SelectedProvider: "work",
		Deployment:       &state.Deployment{Provider: "work", Generation: generation},
		Instance:         instanceToState(inst),
	})
	f.tunCheck = func(context.Context, config.RuntimeRequirements, string) error {
		return errors.New("TUN startup failed: operation not permitted")
	}
	status, err := f.app().Status(context.Background())
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}
	if status.Healthy {
		t.Errorf("Status().Healthy = true despite TUN failure; checks=%#v", status.Checks)
	}
	check, ok := hasCheck(status.Checks, "tun")
	if !ok || check.Status != health.StatusFail {
		t.Errorf("tun check = %#v, found=%v; checks=%#v", check, ok, status.Checks)
	}
}

func TestDoctorReportsTUNFailureAndBlockingOwnership(t *testing.T) {
	t.Run("active TUN failure", func(t *testing.T) {
		f := newTunAppFixture(t)
		generation, _, err := state.AllocateGeneration(f.paths.StateDir, []byte(appTunBaseYAML))
		if err != nil {
			t.Fatal(err)
		}
		saveRecord(t, f, state.Record{
			Version:          state.Version,
			SelectedProvider: "work",
			Deployment:       &state.Deployment{Provider: "work", Generation: generation},
			Instance:         instanceToState(rootInstance("runtime.yaml")),
		})
		f.tunCheck = func(context.Context, config.RuntimeRequirements, string) error {
			return errors.New("TUN startup failed: operation not permitted")
		}
		report := f.app().Doctor(context.Background())
		check := appDoctorCheckByName(t, report, DoctorTUN)
		if check.Status != health.StatusFail || !strings.Contains(check.Detail, "not active") {
			t.Errorf("tun check = %#v, want fail", check)
		}
	})

	t.Run("stopped TUN deployment explains elevation", func(t *testing.T) {
		f := newTunAppFixture(t)
		report := f.app().Doctor(context.Background())
		check := appDoctorCheckByName(t, report, DoctorTUN)
		if check.Status != health.StatusInfo || !strings.Contains(check.Detail, "sudo") {
			t.Errorf("tun check = %#v, want info mentioning sudo", check)
		}
	})

	t.Run("upstream home not a directory rejected", func(t *testing.T) {
		f := newSwitchFixture(t)
		notDir := filepath.Join(t.TempDir(), "mihomo-file")
		if err := os.WriteFile(notDir, []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.prefs.Mihomo.Home = notDir
		report := f.app().Doctor(context.Background())
		check := appDoctorCheckByName(t, report, DoctorPermissions)
		if check.Status != health.StatusFail || !strings.Contains(check.Detail, "not a directory") {
			t.Errorf("permissions check = %#v, want non-directory rejection", check)
		}
	})
}
