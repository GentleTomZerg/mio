package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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

const switchProvidersYAML = `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
    interval: 3600
  travel:
    type: http
    url: https://example.invalid/travel
    path: ./proxy_providers/travel.yaml
    interval: 3600
`

func newSwitchFixture(t *testing.T) *appFixture {
	t.Helper()
	f := newAppFixture(t, switchProvidersYAML, appBaseYAML)
	f.subs.snapshot = subscription.Snapshot{
		Path:    f.cachePath,
		Exists:  true,
		ModTime: f.now,
		Node:    parseAppNode(t, "proxies: []\n"),
	}
	return f
}

func useUniqueLaunches(f *appFixture) {
	f.process.launchHook = func(_ context.Context, path string) (mihomo.Instance, error) {
		return newSwitchInstance(f, path), nil
	}
}

func newSwitchInstance(f *appFixture, path string) mihomo.Instance {
	n := f.process.launchCalls
	pid := 41000 + n
	return mihomo.Instance{
		PID:        pid,
		StartedAt:  f.now.Add(time.Duration(n) * time.Second),
		StartToken: fmt.Sprintf("launch-%d", n),
		Executable: "/stub/mihomo",
		Arguments:  []string{"-d", f.upstream, "-f", path},
		UID:        os.Getuid(),
	}
}

func saveRunningWork(t *testing.T, f *appFixture) (state.Record, mihomo.Instance) {
	t.Helper()
	generation, runtimePath, err := state.AllocateGeneration(f.paths.StateDir, []byte(appBaseYAML))
	if err != nil {
		t.Fatal(err)
	}
	inst := mihomo.Instance{
		PID:        40000,
		StartedAt:  f.now.Add(-time.Hour),
		StartToken: "old-token",
		Executable: "/stub/mihomo",
		Arguments:  []string{"-d", f.upstream, "-f", runtimePath},
		UID:        os.Getuid(),
	}
	record := state.Record{
		Version:          state.Version,
		SelectedProvider: "work",
		Deployment:       &state.Deployment{Provider: "work", Generation: generation},
		Instance:         instanceToState(inst),
	}
	if err := state.Save(f.paths.StateDir, record); err != nil {
		t.Fatal(err)
	}
	return record, inst
}

func failProviderHealth(provider string) func(context.Context, health.Target) health.Result {
	return func(ctx context.Context, target health.Target) health.Result {
		if target.Provider != provider {
			return passingHealth(ctx, target)
		}
		return health.Result{Checks: []health.CheckResult{
			{Name: "process", Status: health.StatusPass, Detail: "owned process alive"},
			{Name: "controller", Status: health.StatusPass, Detail: "ready"},
			{Name: "provider", Status: health.StatusFail, Detail: "provider not loaded"},
			{Name: "proxy", Status: health.StatusInfo, Detail: "not checked (provider unavailable)"},
			{Name: "dashboard", Status: health.StatusPass, Detail: "available"},
		}}
	}
}

func requireContains(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("text = %q, want to contain %q", text, want)
		}
	}
}

func assertNoPending(t *testing.T, f *appFixture) {
	t.Helper()
	if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || exists {
		t.Errorf("pending.json exists=%v err=%v, want cleared", exists, err)
	}
}

func TestSwitchStoppedValidatesCommitsWithoutLaunchingAndStartRebuilds(t *testing.T) {
	f := newSwitchFixture(t)
	useUniqueLaunches(f)
	if err := state.Save(f.paths.StateDir, state.Record{Version: state.Version, SelectedProvider: "work"}); err != nil {
		t.Fatal(err)
	}

	result, err := f.app().SwitchDetailed(context.Background(), "travel")
	if err != nil {
		t.Fatalf("SwitchDetailed() error = %v", err)
	}
	if result.Running || result.Provider != "travel" || result.Generation != "0000001" {
		t.Errorf("switch result = %#v", result)
	}
	if f.process.validateCalls != 1 || f.process.launchCalls != 0 || f.process.stopCalls != 0 {
		t.Errorf("process calls validate=%d launch=%d stop=%d, want 1/0/0", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
	}
	record, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "travel" || record.Deployment == nil || record.Deployment.Provider != "travel" || record.Deployment.Generation != "0000001" || record.Instance != nil || record.PreviousGeneration != "" {
		t.Errorf("state after stopped switch = %#v", record)
	}
	assertNoPending(t, f)
	stoppedRuntime, err := state.ReadRuntime(f.paths.StateDir, "0000001")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stoppedRuntime), "travel:") || strings.Contains(string(stoppedRuntime), "work:") {
		t.Errorf("stopped switch runtime = %s", stoppedRuntime)
	}

	// Manual base edits must take effect on the next ordinary start, which
	// rebuilds a fresh generation instead of launching the validated one.
	basePath := filepath.Join(f.paths.ConfigDir, "base.yaml")
	if err := os.WriteFile(basePath, []byte(strings.Replace(appBaseYAML, "local.example: 10.0.0.1", "local.example: 10.0.0.1\n  manual.example: 10.9.9.9", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	started, err := f.app().StartDetailed(context.Background(), StartOptions{})
	if err != nil {
		t.Fatalf("StartDetailed() error = %v", err)
	}
	if started.Generation == "0000001" || started.Provider != "travel" {
		t.Errorf("start result = %#v, want rebuilt travel generation", started)
	}
	if f.process.launchCalls != 1 || f.process.validateCalls != 2 {
		t.Errorf("process calls validate=%d launch=%d, want 2/1", f.process.validateCalls, f.process.launchCalls)
	}
	record, err = state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "travel" || record.Deployment == nil || record.Deployment.Generation != started.Generation || record.PreviousGeneration != "0000001" || record.Instance == nil {
		t.Errorf("state after start = %#v", record)
	}
	runtimeData, err := state.ReadRuntime(f.paths.StateDir, started.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(runtimeData), "manual.example: 10.9.9.9") {
		t.Errorf("rebuilt runtime missing manual edit:\n%s", runtimeData)
	}
	if _, err := state.ReadRuntime(f.paths.StateDir, "0000001"); err != nil {
		t.Errorf("previous generation was not retained: %v", err)
	}
	assertNoPending(t, f)
}

func TestSwitchStoppedPreparationFailureLeavesStateUnchanged(t *testing.T) {
	t.Run("subscription failure", func(t *testing.T) {
		f := newSwitchFixture(t)
		generation, _, err := state.AllocateGeneration(f.paths.StateDir, []byte(appBaseYAML))
		if err != nil {
			t.Fatal(err)
		}
		record := state.Record{
			Version:          state.Version,
			SelectedProvider: "work",
			Deployment:       &state.Deployment{Provider: "work", Generation: generation},
		}
		if err := state.Save(f.paths.StateDir, record); err != nil {
			t.Fatal(err)
		}
		f.subs.err = errors.New("provider activation required (HTTP 403 Forbidden)")
		_, err = f.app().SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected preparation failure")
		}
		requireContains(t, err.Error(), "preparation", "prepare provider travel", "403", "recovery", "previous selection work", "unchanged")
		if f.process.validateCalls != 0 || f.process.launchCalls != 0 || f.process.stopCalls != 0 {
			t.Errorf("process calls validate=%d launch=%d stop=%d, want none", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("state = %#v, want %#v", loaded, record)
		}
		assertNoPending(t, f)
	})

	t.Run("validation failure", func(t *testing.T) {
		f := newSwitchFixture(t)
		generation, _, err := state.AllocateGeneration(f.paths.StateDir, []byte(appBaseYAML))
		if err != nil {
			t.Fatal(err)
		}
		record := state.Record{
			Version:          state.Version,
			SelectedProvider: "work",
			Deployment:       &state.Deployment{Provider: "work", Generation: generation},
		}
		if err := state.Save(f.paths.StateDir, record); err != nil {
			t.Fatal(err)
		}
		f.process.validateErr = errors.New("runtime rejected by validation")
		_, err = f.app().SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected validation failure")
		}
		requireContains(t, err.Error(), "preparation", "prepare provider travel", "validation", "recovery", "unchanged")
		if f.process.validateCalls != 1 || f.process.launchCalls != 0 || f.process.stopCalls != 0 {
			t.Errorf("process calls validate=%d launch=%d stop=%d, want 1/0/0", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
		}
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != generation {
			t.Errorf("generations = %v, want only %s", entries, generation)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("state = %#v, want %#v", loaded, record)
		}
		assertNoPending(t, f)
	})
}

func TestSwitchRunningPreparationFailureKeepsPreviousServing(t *testing.T) {
	t.Run("subscription failure", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, _ := saveRunningWork(t, f)
		before := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
		f.subs.err = errors.New("provider activation required (HTTP 403 Forbidden)")
		_, err := f.app().SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected preparation failure")
		}
		requireContains(t, err.Error(), "preparation", "prepare provider travel", "403", "recovery", "previous provider work", "generation 0000001", "running unchanged")
		if f.process.validateCalls != 0 || f.process.launchCalls != 0 || f.process.stopCalls != 0 {
			t.Errorf("process calls validate=%d launch=%d stop=%d, want none", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("state = %#v, want %#v", loaded, record)
		}
		after := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
		if !reflect.DeepEqual(before, after) {
			t.Errorf("preparation failure mutated state:\nbefore=%#v\nafter=%#v", before, after)
		}
		assertNoPending(t, f)
	})

	t.Run("validation failure", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, _ := saveRunningWork(t, f)
		before := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
		f.process.validateErr = errors.New("runtime rejected by validation")
		_, err := f.app().SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected validation failure")
		}
		requireContains(t, err.Error(), "preparation", "validation", "recovery", "previous provider work", "running unchanged")
		if f.process.validateCalls != 1 || f.process.launchCalls != 0 || f.process.stopCalls != 0 {
			t.Errorf("process calls validate=%d launch=%d stop=%d, want 1/0/0", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("state = %#v, want %#v", loaded, record)
		}
		after := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
		if !reflect.DeepEqual(before, after) {
			t.Errorf("validation failure mutated state:\nbefore=%#v\nafter=%#v", before, after)
		}
		assertNoPending(t, f)
	})
}

func TestSwitchRunningReplacesAndCommitsSelectionAtomically(t *testing.T) {
	f := newSwitchFixture(t)
	_, oldInst := saveRunningWork(t, f)
	useUniqueLaunches(f)

	result, err := f.app().SwitchDetailed(context.Background(), "travel")
	if err != nil {
		t.Fatalf("SwitchDetailed() error = %v", err)
	}
	if !result.Running || result.Provider != "travel" || result.Generation != "0000002" || result.PreviousGeneration != "0000001" {
		t.Errorf("switch result = %#v", result)
	}
	if result.Instance.PID != 41001 {
		t.Errorf("candidate pid = %d, want 41001", result.Instance.PID)
	}
	if f.process.validateCalls != 1 || f.process.launchCalls != 1 || f.process.stopCalls != 1 {
		t.Errorf("process calls validate=%d launch=%d stop=%d, want 1/1/1", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
	}
	if len(f.process.stopped) != 1 || f.process.stopped[0].PID != oldInst.PID {
		t.Errorf("stopped instances = %#v, want old pid %d", f.process.stopped, oldInst.PID)
	}
	record, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "travel" || record.Deployment == nil || record.Deployment.Provider != "travel" || record.Deployment.Generation != "0000002" || record.PreviousGeneration != "0000001" || record.Instance == nil || record.Instance.PID != 41001 {
		t.Errorf("state after running switch = %#v", record)
	}
	assertNoPending(t, f)
	runtimeData, err := state.ReadRuntime(f.paths.StateDir, "0000002")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(runtimeData), "travel:") || strings.Contains(string(runtimeData), "work:") {
		t.Errorf("runtime = %s", runtimeData)
	}
	if _, err := state.ReadRuntime(f.paths.StateDir, "0000001"); err != nil {
		t.Errorf("previous generation missing: %v", err)
	}
	runningProvider, running, err := f.app().RunningProvider(record)
	if err != nil || !running || runningProvider != "travel" {
		t.Errorf("RunningProvider() = %q, %v, %v; want travel true nil", runningProvider, running, err)
	}
}

func TestSwitchRunningActivationFailuresRollbackPrevious(t *testing.T) {
	t.Run("candidate launch failure", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, oldInst := saveRunningWork(t, f)
		f.process.launchHook = func(_ context.Context, path string) (mihomo.Instance, error) {
			data, err := os.ReadFile(path)
			if err != nil {
				return mihomo.Instance{}, err
			}
			if strings.Contains(string(data), "travel:") {
				return mihomo.Instance{}, errors.New("candidate launch refused")
			}
			return newSwitchInstance(f, path), nil
		}
		_, err := f.app().SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected activation failure")
		}
		requireContains(t, err.Error(), "failed during activation", "travel", "recovery", "rollback succeeded", "previous provider work", "generation 0000001", "candidate launch refused")
		if f.process.launchCalls != 2 || f.process.stopCalls != 1 {
			t.Errorf("process calls launch=%d stop=%d, want 2/1", f.process.launchCalls, f.process.stopCalls)
		}
		if len(f.process.stopped) != 1 || f.process.stopped[0].PID != oldInst.PID {
			t.Errorf("stopped = %#v, want old instance only", f.process.stopped)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.SelectedProvider != "work" || loaded.Deployment == nil || loaded.Deployment.Provider != "work" || loaded.Deployment.Generation != "0000001" || loaded.Instance == nil || loaded.Instance.PID != 41002 {
			t.Errorf("state after rollback = %#v", loaded)
		}
		if loaded.Instance.PID == record.Instance.PID {
			t.Errorf("rollback did not record reactivated instance: %#v", loaded.Instance)
		}
		assertNoPending(t, f)
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "0000001" {
			t.Errorf("generations after rollback = %v, want only previous", entries)
		}
	})

	t.Run("candidate health failure", func(t *testing.T) {
		f := newSwitchFixture(t)
		saveRunningWork(t, f)
		useUniqueLaunches(f)
		f.healthCheck = failProviderHealth("travel")
		_, err := f.app().SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected activation failure")
		}
		requireContains(t, err.Error(), "failed during activation", "travel", "startup readiness failed for provider travel", "provider not loaded", "recovery", "rollback succeeded", "previous provider work", "generation 0000001")
		if f.process.launchCalls != 2 || f.process.stopCalls != 2 {
			t.Errorf("process calls launch=%d stop=%d, want 2/2", f.process.launchCalls, f.process.stopCalls)
		}
		if len(f.process.stopped) != 2 || f.process.stopped[0].PID != 40000 || f.process.stopped[1].PID != 41001 {
			t.Errorf("stopped = %#v, want old then candidate", f.process.stopped)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.SelectedProvider != "work" || loaded.Deployment == nil || loaded.Deployment.Provider != "work" || loaded.Deployment.Generation != "0000001" || loaded.Instance == nil || loaded.Instance.PID != 41002 {
			t.Errorf("state after rollback = %#v", loaded)
		}
		assertNoPending(t, f)
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "0000001" {
			t.Errorf("generations after rollback = %v, want only previous", entries)
		}
	})

	t.Run("rollback reactivation failure preserves evidence", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, _ := saveRunningWork(t, f)
		f.healthCheck = failProviderHealth("travel")
		f.process.launchHook = func(_ context.Context, path string) (mihomo.Instance, error) {
			data, err := os.ReadFile(path)
			if err != nil {
				return mihomo.Instance{}, err
			}
			if strings.Contains(string(data), "travel:") {
				return newSwitchInstance(f, path), nil
			}
			return mihomo.Instance{}, errors.New("rollback relaunch refused")
		}
		_, err := f.app().SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected double failure")
		}
		requireContains(t, err.Error(), "failed during activation", "travel", "startup readiness failed for provider travel", "recovery failed", "rollback unsuccessful", "rollback relaunch refused", "recovery evidence retained", "mio doctor", "mio recover")
		if f.process.launchCalls != 2 || f.process.stopCalls != 2 {
			t.Errorf("process calls launch=%d stop=%d, want 2/2", f.process.launchCalls, f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("state = %#v, want original %#v", loaded, record)
		}
		pending, exists, err := state.LoadPending(f.paths.StateDir)
		if err != nil || !exists {
			t.Fatalf("pending exists=%v err=%v, want retained evidence", exists, err)
		}
		if pending.Operation != "switch" || pending.Phase != "activating" || pending.Candidate != "0000002" || !pending.WasRunning || pending.Previous != "0000001" || pending.Instance == nil {
			t.Errorf("pending evidence = %#v", pending)
		}
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 2 {
			t.Errorf("generations retained = %v, want previous and candidate", entries)
		}
	})

	t.Run("rollback stop candidate failure preserves evidence", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, _ := saveRunningWork(t, f)
		useUniqueLaunches(f)
		f.healthCheck = failProviderHealth("travel")
		f.process.stopHook = func(_ context.Context, inst mihomo.Instance) error {
			if inst.PID == 40000 {
				return nil
			}
			return errors.New("candidate stop refused")
		}
		_, err := f.app().SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected double failure")
		}
		requireContains(t, err.Error(), "failed during activation", "travel", "recovery failed", "rollback unsuccessful", "stop candidate provider travel", "candidate stop refused", "recovery evidence retained")
		if f.process.launchCalls != 1 || f.process.stopCalls != 2 {
			t.Errorf("process calls launch=%d stop=%d, want 1/2", f.process.launchCalls, f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("state = %#v, want original %#v", loaded, record)
		}
		if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || !exists {
			t.Errorf("pending exists=%v err=%v, want retained evidence", exists, err)
		}
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 2 {
			t.Errorf("generations retained = %v, want previous and candidate", entries)
		}
	})
}

func TestSwitchRunningStopPreviousFailure(t *testing.T) {
	t.Run("previous still serving", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, _ := saveRunningWork(t, f)
		useUniqueLaunches(f)
		f.process.stopErr = errors.New("stop previous refused")
		_, err := f.app().SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected stop failure")
		}
		requireContains(t, err.Error(), "failed during activation", "travel", "stop previous provider work", "stop previous refused", "recovery", "rollback not required", "previous provider work", "still serving unchanged")
		if f.process.launchCalls != 0 || f.process.stopCalls != 1 {
			t.Errorf("process calls launch=%d stop=%d, want 0/1", f.process.launchCalls, f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("state = %#v, want unchanged %#v", loaded, record)
		}
		assertNoPending(t, f)
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "0000001" {
			t.Errorf("generations = %v, want candidate removed", entries)
		}
	})

	t.Run("previous exited despite stop error reactivates", func(t *testing.T) {
		f := newSwitchFixture(t)
		saveRunningWork(t, f)
		useUniqueLaunches(f)
		oldGone := false
		f.process.stopHook = func(_ context.Context, inst mihomo.Instance) error {
			if inst.PID == 40000 {
				oldGone = true
				return errors.New("stop reported error after exit")
			}
			return nil
		}
		f.process.checkHook = func(inst mihomo.Instance) (platform.ProcessIdentity, error) {
			if oldGone && inst.PID == 40000 {
				return platform.ProcessIdentity{}, mihomo.ErrProcessExited
			}
			return platform.ProcessIdentity{
				PID:        inst.PID,
				StartedAt:  inst.StartedAt,
				StartToken: inst.StartToken,
				Executable: inst.Executable,
				Arguments:  inst.Arguments,
				UID:        inst.UID,
			}, nil
		}
		_, err := f.app().SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected stop failure")
		}
		requireContains(t, err.Error(), "failed during activation", "travel", "stop reported error after exit", "recovery", "rollback succeeded", "previous provider work", "generation 0000001")
		if f.process.launchCalls != 1 || f.process.stopCalls != 1 {
			t.Errorf("process calls launch=%d stop=%d, want 1/1", f.process.launchCalls, f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.SelectedProvider != "work" || loaded.Deployment == nil || loaded.Deployment.Provider != "work" || loaded.Deployment.Generation != "0000001" || loaded.Instance == nil || loaded.Instance.PID != 41001 {
			t.Errorf("state after reactivation = %#v", loaded)
		}
		assertNoPending(t, f)
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "0000001" {
			t.Errorf("generations = %v, want candidate removed", entries)
		}
	})
}

func TestSwitchCommitFailureRollsBackAndReports(t *testing.T) {
	t.Run("stopped switch", func(t *testing.T) {
		f := newSwitchFixture(t)
		useUniqueLaunches(f)
		initial := state.Record{Version: state.Version, SelectedProvider: "work"}
		if err := state.Save(f.paths.StateDir, initial); err != nil {
			t.Fatal(err)
		}
		a := f.app()
		a.persistState = func(stateDir string, record state.Record) error {
			if record.SelectedProvider == "travel" {
				return errors.New("disk full")
			}
			return state.Save(stateDir, record)
		}
		_, err := a.SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected commit failure")
		}
		requireContains(t, err.Error(), "failed during commit", "travel", "commit deployment and selection", "disk full", "recovery", "previous selection work", "unchanged")
		if f.process.validateCalls != 1 || f.process.launchCalls != 0 || f.process.stopCalls != 0 {
			t.Errorf("process calls validate=%d launch=%d stop=%d, want 1/0/0", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, initial) {
			t.Errorf("state = %#v, want %#v", loaded, initial)
		}
		assertNoPending(t, f)
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("generations after commit failure = %v, want candidate removed", entries)
		}
	})

	t.Run("running switch", func(t *testing.T) {
		f := newSwitchFixture(t)
		saveRunningWork(t, f)
		useUniqueLaunches(f)
		a := f.app()
		a.persistState = func(stateDir string, record state.Record) error {
			if record.SelectedProvider == "travel" {
				return errors.New("disk full")
			}
			return state.Save(stateDir, record)
		}
		_, err := a.SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected commit failure")
		}
		requireContains(t, err.Error(), "failed during commit", "travel", "commit deployment state", "disk full", "recovery", "rollback succeeded", "previous provider work", "generation 0000001")
		if f.process.launchCalls != 2 || f.process.stopCalls != 2 {
			t.Errorf("process calls launch=%d stop=%d, want 2/2", f.process.launchCalls, f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.SelectedProvider != "work" || loaded.Deployment == nil || loaded.Deployment.Provider != "work" || loaded.Deployment.Generation != "0000001" || loaded.Instance == nil || loaded.Instance.PID != 41002 {
			t.Errorf("state after commit rollback = %#v", loaded)
		}
		assertNoPending(t, f)
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "0000001" {
			t.Errorf("generations after commit rollback = %v, want only previous", entries)
		}
	})
}

func TestTemporaryStartPreservesSelectionAndReportsRunningState(t *testing.T) {
	f := newSwitchFixture(t)
	useUniqueLaunches(f)
	if err := state.Save(f.paths.StateDir, state.Record{Version: state.Version, SelectedProvider: "work"}); err != nil {
		t.Fatal(err)
	}
	result, err := f.app().StartDetailed(context.Background(), StartOptions{Provider: "travel"})
	if err != nil {
		t.Fatalf("temporary StartDetailed() error = %v", err)
	}
	if result.Noop || result.Provider != "travel" || result.Generation != "0000001" {
		t.Errorf("temporary start result = %#v", result)
	}
	record, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "work" || record.Deployment == nil || record.Deployment.Provider != "travel" || record.Deployment.Generation != "0000001" || record.Instance == nil {
		t.Errorf("state after temporary start = %#v", record)
	}
	runningProvider, running, err := f.app().RunningProvider(record)
	if err != nil || !running || runningProvider != "travel" {
		t.Errorf("RunningProvider() = %q, %v, %v; want travel true nil", runningProvider, running, err)
	}

	// Ordinary start against the healthy running temporary deployment is a no-op.
	noop, err := f.app().StartDetailed(context.Background(), StartOptions{})
	if err != nil {
		t.Fatalf("ordinary start error = %v", err)
	}
	if !noop.Noop || noop.Provider != "travel" || noop.Generation != "0000001" {
		t.Errorf("ordinary start result = %#v", noop)
	}
	if f.process.launchCalls != 1 || f.process.validateCalls != 1 || f.process.stopCalls != 0 {
		t.Errorf("process calls validate=%d launch=%d stop=%d, want 1/1/0", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
	}

	// An explicit different provider conflicts with guidance and preserves state.
	_, err = f.app().StartDetailed(context.Background(), StartOptions{Provider: "work"})
	if err == nil {
		t.Fatal("explicit different provider start expected conflict")
	}
	requireContains(t, err.Error(), "provider conflict", "travel", "work", "restart", "switch")
	if f.process.launchCalls != 1 || f.process.stopCalls != 0 {
		t.Errorf("conflicting start mutated process: launch=%d stop=%d", f.process.launchCalls, f.process.stopCalls)
	}
	after, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, record) {
		t.Errorf("conflicting start mutated state: %#v", after)
	}

	// An unhealthy running deployment is reported without stopping it.
	f.healthCheck = failProviderHealth("travel")
	_, err = f.app().StartDetailed(context.Background(), StartOptions{})
	if err == nil {
		t.Fatal("unhealthy running start expected error")
	}
	requireContains(t, err.Error(), "running deployment is unhealthy", "provider", "provider not loaded")
	if f.process.launchCalls != 1 || f.process.stopCalls != 0 {
		t.Errorf("unhealthy start mutated process: launch=%d stop=%d", f.process.launchCalls, f.process.stopCalls)
	}
}

func TestSwitchRetainsManagedDNSAcrossSwitchRollbackAndStop(t *testing.T) {
	f := newSwitchFixture(t)
	useUniqueLaunches(f)
	original := platform.AutomaticDNS()
	dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": original})
	f.dns = dns
	f.prefs.DNS = config.DNSPreferences{Manage: true, NetworkService: "auto", Server: "198.18.0.2"}
	if err := state.Save(f.paths.StateDir, state.Record{Version: state.Version, SelectedProvider: "work"}); err != nil {
		t.Fatal(err)
	}
	a := f.app()
	if _, err := a.StartDetailed(context.Background(), StartOptions{}); err != nil {
		t.Fatalf("StartDetailed() error = %v", err)
	}
	if len(dns.writes) != 1 {
		t.Fatalf("DNS writes after start = %#v, want 1", dns.writes)
	}
	if _, err := a.SwitchDetailed(context.Background(), "travel"); err != nil {
		t.Fatalf("SwitchDetailed() error = %v", err)
	}
	if len(dns.writes) != 1 {
		t.Errorf("successful switch rewrote DNS: %#v", dns.writes)
	}
	recordDNS := dnsRecordFromDisk(t, f)
	if recordDNS.Original.Mode != string(platform.DNSModeAutomatic) || recordDNS.Service != "Wi-Fi" {
		t.Errorf("DNS ownership after switch = %#v, want retained original", recordDNS)
	}

	// A failed switch activation reactivates the running deployment without
	// restoring original DNS while that deployment is still serving.
	a.HealthCheck = failProviderHealth("work")
	_, err := a.SwitchDetailed(context.Background(), "work")
	if err == nil {
		t.Fatal("SwitchDetailed() expected activation failure")
	}
	requireContains(t, err.Error(), "rollback succeeded", "previous provider travel")
	if len(dns.writes) != 1 {
		t.Errorf("failed switch rollback rewrote DNS: %#v", dns.writes)
	}
	recordDNS = dnsRecordFromDisk(t, f)
	if recordDNS.Original.Mode != string(platform.DNSModeAutomatic) {
		t.Errorf("DNS ownership after rollback = %#v, want retained original", recordDNS)
	}
	loaded, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.SelectedProvider != "travel" || loaded.Deployment == nil || loaded.Deployment.Provider != "travel" {
		t.Errorf("state after failed switch rollback = %#v", loaded)
	}

	if _, err := a.StopDetailed(context.Background()); err != nil {
		t.Fatalf("StopDetailed() error = %v", err)
	}
	if len(dns.writes) != 2 {
		t.Errorf("DNS writes after stop = %#v, want restore write", dns.writes)
	}
	assertDNSValue(t, dns.values["Wi-Fi"], original)
	if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
		t.Errorf("dns.json exists=%v err=%v after stop, want cleared", exists, err)
	}
}

func TestSwitchPendingJournalFailuresReportRecovery(t *testing.T) {
	t.Run("initial pending save failure keeps previous serving", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, _ := saveRunningWork(t, f)
		useUniqueLaunches(f)
		a := f.app()
		a.persistPending = func(string, state.Pending) error {
			return errors.New("pending disk full")
		}
		_, err := a.SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected pending failure")
		}
		requireContains(t, err.Error(), "preparation", "prepare provider travel", "persist pending intent", "pending disk full", "recovery", "previous provider work", "running unchanged")
		if f.process.validateCalls != 1 || f.process.launchCalls != 0 || f.process.stopCalls != 0 {
			t.Errorf("process calls validate=%d launch=%d stop=%d, want 1/0/0", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("state = %#v, want %#v", loaded, record)
		}
		if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || exists {
			t.Errorf("pending exists=%v err=%v, want none", exists, err)
		}
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "0000001" {
			t.Errorf("generations = %v, want candidate removed", entries)
		}
	})

	t.Run("launching intent failure after stop reactivates previous", func(t *testing.T) {
		f := newSwitchFixture(t)
		saveRunningWork(t, f)
		useUniqueLaunches(f)
		a := f.app()
		a.persistPending = func(stateDir string, pending state.Pending) error {
			if pending.Phase == "launching" {
				return errors.New("pending write failed")
			}
			return state.SavePending(stateDir, pending)
		}
		_, err := a.SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected pending failure")
		}
		requireContains(t, err.Error(), "failed during activation", "persist launch intent", "pending write failed", "recovery", "rollback succeeded", "previous provider work", "generation 0000001")
		if f.process.launchCalls != 1 || f.process.stopCalls != 1 {
			t.Errorf("process calls launch=%d stop=%d, want 1/1", f.process.launchCalls, f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.SelectedProvider != "work" || loaded.Deployment == nil || loaded.Deployment.Provider != "work" || loaded.Deployment.Generation != "0000001" || loaded.Instance == nil || loaded.Instance.PID != 41001 {
			t.Errorf("state after pending failure rollback = %#v", loaded)
		}
		assertNoPending(t, f)
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "0000001" {
			t.Errorf("generations = %v, want candidate removed", entries)
		}
	})

	t.Run("pending clear failure after rollback reports success and evidence", func(t *testing.T) {
		f := newSwitchFixture(t)
		saveRunningWork(t, f)
		useUniqueLaunches(f)
		f.healthCheck = failProviderHealth("travel")
		a := f.app()
		a.discardPending = func(string) error {
			return errors.New("clear pending refused")
		}
		_, err := a.SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected recovery cleanup failure")
		}
		requireContains(t, err.Error(), "switch provider travel failed during activation", "recovery: rollback succeeded", "reactivated previous provider work", "generation 0000001", "clearing pending state failed", "clear pending refused", "evidence retained", "mio recover")
		if strings.Contains(err.Error(), "rollback unsuccessful") || strings.Contains(err.Error(), "recovery failed") {
			t.Errorf("error misreported successful rollback: %q", err.Error())
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.SelectedProvider != "work" || loaded.Deployment == nil || loaded.Deployment.Provider != "work" || loaded.Deployment.Generation != "0000001" || loaded.Instance == nil || loaded.Instance.PID != 41002 {
			t.Errorf("state after rollback cleanup failure = %#v", loaded)
		}
		if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || !exists {
			t.Errorf("pending exists=%v err=%v, want retained evidence", exists, err)
		}
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 2 {
			t.Errorf("generations retained = %v, want previous and candidate evidence", entries)
		}
	})

	t.Run("pending clear failure after stopped commit reports committed outcome", func(t *testing.T) {
		f := newSwitchFixture(t)
		if err := state.Save(f.paths.StateDir, state.Record{Version: state.Version, SelectedProvider: "work"}); err != nil {
			t.Fatal(err)
		}
		a := f.app()
		a.discardPending = func(string) error {
			return errors.New("clear pending refused")
		}
		_, err := a.SwitchDetailed(context.Background(), "travel")
		if err == nil {
			t.Fatal("SwitchDetailed() expected post-commit cleanup failure")
		}
		requireContains(t, err.Error(), "switch provider travel failed while clearing pending state after commit", "clear pending refused", "recovery", "selection travel and deployment generation 0000001 remain committed", "mio recover")
		if strings.Contains(err.Error(), "rollback unsuccessful") {
			t.Errorf("error misreported committed switch as rollback failure: %q", err.Error())
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.SelectedProvider != "travel" || loaded.Deployment == nil || loaded.Deployment.Provider != "travel" || loaded.Deployment.Generation != "0000001" || loaded.Instance != nil {
			t.Errorf("state after stopped commit cleanup failure = %#v", loaded)
		}
		if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || !exists {
			t.Errorf("pending exists=%v err=%v, want retained evidence", exists, err)
		}
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "0000001" {
			t.Errorf("generations after committed cleanup failure = %v", entries)
		}
	})
}
