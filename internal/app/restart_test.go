package app

import (
	"context"
	"errors"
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
)

func TestRestartFromStoppedLaunchesFreshGenerationWithoutChangingSelection(t *testing.T) {
	t.Run("ordinary persisted selection", func(t *testing.T) {
		f := newSwitchFixture(t)
		useUniqueLaunches(f)
		if err := state.Save(f.paths.StateDir, state.Record{Version: state.Version, SelectedProvider: "work"}); err != nil {
			t.Fatal(err)
		}

		result, err := f.app().RestartDetailed(context.Background(), StartOptions{})
		if err != nil {
			t.Fatalf("RestartDetailed() error = %v", err)
		}
		if result.Provider != "work" || result.Generation != "0000001" || result.Instance.PID != 41001 || result.PreviousGeneration != "" {
			t.Errorf("restart result = %#v", result)
		}
		if f.process.validateCalls != 1 || f.process.launchCalls != 1 || f.process.stopCalls != 0 {
			t.Errorf("process calls validate=%d launch=%d stop=%d, want 1/1/0", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
		}
		record, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if record.SelectedProvider != "work" || record.Deployment == nil || record.Deployment.Provider != "work" || record.Deployment.Generation != "0000001" || record.Instance == nil || record.Instance.PID != 41001 {
			t.Errorf("state after restart = %#v", record)
		}
		assertNoPending(t, f)
		runtimeData, err := state.ReadRuntime(f.paths.StateDir, "0000001")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(runtimeData), "work:") || strings.Contains(string(runtimeData), "travel:") {
			t.Errorf("runtime = %s", runtimeData)
		}
	})

	t.Run("ordinary resolves default provider while preserving persisted selection", func(t *testing.T) {
		f := newSwitchFixture(t)
		useUniqueLaunches(f)
		f.prefs.DefaultProvider = "travel"
		if err := state.Save(f.paths.StateDir, state.Record{Version: state.Version}); err != nil {
			t.Fatal(err)
		}
		result, err := f.app().RestartDetailed(context.Background(), StartOptions{})
		if err != nil {
			t.Fatalf("RestartDetailed() error = %v", err)
		}
		if result.Provider != "travel" || result.Generation != "0000001" {
			t.Errorf("restart result = %#v, want travel from default-provider", result)
		}
		record, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if record.SelectedProvider != "" || record.Deployment == nil || record.Deployment.Provider != "travel" {
			t.Errorf("state after default-provider restart = %#v", record)
		}
	})

	t.Run("explicit temporary provider preserves selected provider", func(t *testing.T) {
		f := newSwitchFixture(t)
		useUniqueLaunches(f)
		if err := state.Save(f.paths.StateDir, state.Record{Version: state.Version, SelectedProvider: "work"}); err != nil {
			t.Fatal(err)
		}
		result, err := f.app().RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
		if err != nil {
			t.Fatalf("RestartDetailed() error = %v", err)
		}
		if result.Provider != "travel" || result.Generation != "0000001" {
			t.Errorf("restart result = %#v", result)
		}
		record, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if record.SelectedProvider != "work" || record.Deployment == nil || record.Deployment.Provider != "travel" || record.Instance == nil {
			t.Errorf("state after temporary restart = %#v", record)
		}
	})

	t.Run("reconciles exited instance before launching", func(t *testing.T) {
		f := newSwitchFixture(t)
		generation, _, err := state.AllocateGeneration(f.paths.StateDir, []byte(appBaseYAML))
		if err != nil {
			t.Fatal(err)
		}
		stale := mihomo.Instance{PID: 39999, StartedAt: f.now.Add(-time.Hour), StartToken: "stale", Executable: "/stub/mihomo", Arguments: []string{"-f", "stale"}, UID: os.Getuid()}
		record := state.Record{
			Version:          state.Version,
			SelectedProvider: "work",
			Deployment:       &state.Deployment{Provider: "work", Generation: generation},
			Instance:         instanceToState(stale),
		}
		if err := state.Save(f.paths.StateDir, record); err != nil {
			t.Fatal(err)
		}
		f.process.checkHook = func(inst mihomo.Instance) (platform.ProcessIdentity, error) {
			if inst.PID == stale.PID {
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
		f.process.launchHook = func(_ context.Context, path string) (mihomo.Instance, error) {
			return newSwitchInstance(f, path), nil
		}
		result, err := f.app().RestartDetailed(context.Background(), StartOptions{})
		if err != nil {
			t.Fatalf("RestartDetailed() error = %v", err)
		}
		if result.Generation == generation || result.Generation != "0000002" {
			t.Errorf("generation = %q, want fresh 0000002", result.Generation)
		}
		if f.process.stopCalls != 0 || f.process.launchCalls != 1 {
			t.Errorf("process calls stop=%d launch=%d, want 0/1", f.process.stopCalls, f.process.launchCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Instance == nil || loaded.Instance.PID == stale.PID || loaded.Deployment == nil || loaded.Deployment.Generation != result.Generation {
			t.Errorf("state after stale reconcile restart = %#v", loaded)
		}
	})
}

func TestRestartRunningReplacesProcessAndResolvesOrdinarySelection(t *testing.T) {
	f := newSwitchFixture(t)
	_, oldInst := saveRunningWork(t, f)
	useUniqueLaunches(f)

	// Explicit provider replaces the running deployment temporarily.
	result, err := f.app().RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
	if err != nil {
		t.Fatalf("RestartDetailed(travel) error = %v", err)
	}
	if result.Provider != "travel" || result.Generation != "0000002" || result.PreviousGeneration != "0000001" || result.Instance.PID != 41001 {
		t.Errorf("temporary restart result = %#v", result)
	}
	if f.process.validateCalls != 1 || f.process.launchCalls != 1 || f.process.stopCalls != 1 {
		t.Errorf("process calls validate=%d launch=%d stop=%d, want 1/1/1", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
	}
	if len(f.process.stopped) != 1 || !reflect.DeepEqual(f.process.stopped[0], oldInst) {
		t.Errorf("stopped instances = %#v, want exact previous identity %#v", f.process.stopped, oldInst)
	}
	loaded, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.SelectedProvider != "work" || loaded.Deployment == nil || loaded.Deployment.Provider != "travel" || loaded.Deployment.Generation != "0000002" || loaded.PreviousGeneration != "0000001" || loaded.Instance == nil || loaded.Instance.PID != 41001 {
		t.Errorf("state after temporary restart = %#v", loaded)
	}
	assertNoPending(t, f)

	// An ordinary restart resolves persisted work and replaces the temporary
	// travel deployment without changing selection.
	ordinary, err := f.app().RestartDetailed(context.Background(), StartOptions{})
	if err != nil {
		t.Fatalf("ordinary RestartDetailed() error = %v", err)
	}
	if ordinary.Provider != "work" || ordinary.Generation != "0000003" || ordinary.PreviousGeneration != "0000002" || ordinary.Instance.PID != 41002 {
		t.Errorf("ordinary restart result = %#v", ordinary)
	}
	if f.process.validateCalls != 2 || f.process.launchCalls != 2 || f.process.stopCalls != 2 {
		t.Errorf("process calls validate=%d launch=%d stop=%d, want 2/2/2", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
	}
	if len(f.process.stopped) != 2 || f.process.stopped[1].PID != 41001 {
		t.Errorf("stopped instances = %#v, want second stop to target temporary deployment", f.process.stopped)
	}
	loaded, err = state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.SelectedProvider != "work" || loaded.Deployment == nil || loaded.Deployment.Provider != "work" || loaded.Deployment.Generation != "0000003" || loaded.PreviousGeneration != "0000002" || loaded.Instance == nil || loaded.Instance.PID != 41002 {
		t.Errorf("state after ordinary restart = %#v", loaded)
	}
	assertNoPending(t, f)
	runtimeData, err := state.ReadRuntime(f.paths.StateDir, "0000003")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(runtimeData), "work:") || strings.Contains(string(runtimeData), "travel:") {
		t.Errorf("ordinary restart runtime = %s", runtimeData)
	}
	if _, err := state.ReadRuntime(f.paths.StateDir, "0000002"); err != nil {
		t.Errorf("previous generation was not retained: %v", err)
	}
}

func TestRestartCompletesPreparationBeforeStoppingPreviousProcess(t *testing.T) {
	f := newSwitchFixture(t)
	oldRecord, oldInst := saveRunningWork(t, f)
	useUniqueLaunches(f)
	var events []string
	f.process.validateHook = func(context.Context, string) error {
		events = append(events, "validate")
		return nil
	}
	f.process.stopHook = func(_ context.Context, inst mihomo.Instance) error {
		if inst.PID != oldInst.PID || inst.StartToken != oldInst.StartToken {
			t.Errorf("stopped instance = %#v, want previous identity %#v", inst, oldInst)
		}
		if f.subs.calls != 1 {
			t.Errorf("subscription preparation calls at stop = %d, want 1", f.subs.calls)
		}
		if f.process.validateCalls != 1 {
			t.Errorf("validation calls at stop = %d, want 1", f.process.validateCalls)
		}
		events = append(events, "stop")
		return nil
	}
	f.process.launchHook = func(_ context.Context, path string) (mihomo.Instance, error) {
		if len(events) != 2 || events[0] != "validate" || events[1] != "stop" {
			t.Errorf("events at launch = %v, want preparation and verified stop first", events)
		}
		events = append(events, "launch")
		return newSwitchInstance(f, path), nil
	}

	if _, err := f.app().RestartDetailed(context.Background(), StartOptions{}); err != nil {
		t.Fatalf("RestartDetailed() error = %v", err)
	}
	if !reflect.DeepEqual(events, []string{"validate", "stop", "launch"}) {
		t.Errorf("ordering events = %v, want validate then stop then launch", events)
	}
	if f.subs.calls != 1 || f.subs.provider.Name != "work" {
		t.Errorf("subscription preparation calls=%d provider=%q, want 1 work", f.subs.calls, f.subs.provider.Name)
	}
	loaded, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.SelectedProvider != oldRecord.SelectedProvider || loaded.Deployment == nil || loaded.Deployment.Provider != "work" {
		t.Errorf("state after ordered restart = %#v", loaded)
	}
}

func TestRestartRunningPreparationFailureKeepsPreviousServing(t *testing.T) {
	t.Run("validation failure", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, _ := saveRunningWork(t, f)
		useUniqueLaunches(f)
		before := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
		f.process.validateErr = errors.New("runtime rejected by validation")

		_, err := f.app().RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
		if err == nil {
			t.Fatal("RestartDetailed() expected validation failure")
		}
		requireContains(t, err.Error(), "restart provider travel failed during preparation", "prepare provider travel", "validation", "recovery", "previous provider work", "generation 0000001", "running unchanged")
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
		assertNoPending(t, f)
		after := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
		if !reflect.DeepEqual(before, after) {
			t.Errorf("preparation failure mutated files:\nbefore=%#v\nafter=%#v", before, after)
		}
	})

	t.Run("subscription failure", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, _ := saveRunningWork(t, f)
		useUniqueLaunches(f)
		f.subs.err = errors.New("provider activation required (HTTP 403 Forbidden)")

		_, err := f.app().RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
		if err == nil {
			t.Fatal("RestartDetailed() expected subscription failure")
		}
		requireContains(t, err.Error(), "restart provider travel failed during preparation", "prepare provider travel", "403", "recovery", "previous provider work", "generation 0000001", "running unchanged")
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
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "0000001" {
			t.Errorf("generations = %v, want only previous", entries)
		}
	})
}

func TestRestartRunningActivationFailuresRollbackPrevious(t *testing.T) {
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
		_, err := f.app().RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
		if err == nil {
			t.Fatal("RestartDetailed() expected activation failure")
		}
		requireContains(t, err.Error(), "restart provider travel failed during activation", "launch provider travel", "candidate launch refused", "recovery", "rollback succeeded", "previous provider work", "generation 0000001")
		if f.process.launchCalls != 2 || f.process.stopCalls != 1 {
			t.Errorf("process calls launch=%d stop=%d, want 2/1", f.process.launchCalls, f.process.stopCalls)
		}
		if len(f.process.stopped) != 1 || f.process.stopped[0].PID != oldInst.PID {
			t.Errorf("stopped = %#v, want previous instance only", f.process.stopped)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.SelectedProvider != "work" || loaded.Deployment == nil || loaded.Deployment.Provider != "work" || loaded.Deployment.Generation != "0000001" || loaded.Instance == nil || loaded.Instance.PID != 41002 || loaded.Instance.PID == record.Instance.PID {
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

	t.Run("candidate health failure", func(t *testing.T) {
		f := newSwitchFixture(t)
		saveRunningWork(t, f)
		useUniqueLaunches(f)
		f.healthCheck = failProviderHealth("travel")
		_, err := f.app().RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
		if err == nil {
			t.Fatal("RestartDetailed() expected health failure")
		}
		requireContains(t, err.Error(), "restart provider travel failed during activation", "startup readiness failed for provider travel", "provider not loaded", "recovery", "rollback succeeded", "previous provider work", "generation 0000001")
		if f.process.launchCalls != 2 || f.process.stopCalls != 2 {
			t.Errorf("process calls launch=%d stop=%d, want 2/2", f.process.launchCalls, f.process.stopCalls)
		}
		if len(f.process.stopped) != 2 || f.process.stopped[0].PID != 40000 || f.process.stopped[1].PID != 41001 {
			t.Errorf("stopped = %#v, want previous then candidate", f.process.stopped)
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
		_, err := f.app().RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
		if err == nil {
			t.Fatal("RestartDetailed() expected double failure")
		}
		requireContains(t, err.Error(), "restart provider travel failed during activation", "startup readiness failed for provider travel", "recovery failed", "rollback unsuccessful", "rollback relaunch refused", "recovery evidence retained", "mio doctor", "mio recover")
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
		if pending.Operation != "restart" || pending.Phase != "activating" || pending.Candidate != "0000002" || !pending.WasRunning || pending.Previous != "0000001" || pending.Instance == nil {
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

	t.Run("commit failure rolls back and reports restart", func(t *testing.T) {
		f := newSwitchFixture(t)
		saveRunningWork(t, f)
		useUniqueLaunches(f)
		a := f.app()
		a.persistState = func(stateDir string, record state.Record) error {
			if record.Deployment != nil && record.Deployment.Provider == "travel" {
				return errors.New("disk full")
			}
			return state.Save(stateDir, record)
		}
		_, err := a.RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
		if err == nil {
			t.Fatal("RestartDetailed() expected commit failure")
		}
		requireContains(t, err.Error(), "restart provider travel failed during commit", "commit deployment state", "disk full", "recovery", "rollback succeeded", "previous provider work", "generation 0000001")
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

func TestRestartStopPreviousFailuresFollowRecoveryRules(t *testing.T) {
	t.Run("previous still serving", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, _ := saveRunningWork(t, f)
		useUniqueLaunches(f)
		f.process.stopErr = errors.New("stop previous refused")
		_, err := f.app().RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
		if err == nil {
			t.Fatal("RestartDetailed() expected stop failure")
		}
		requireContains(t, err.Error(), "restart provider travel failed during activation", "stop previous provider work", "stop previous refused", "recovery", "rollback not required", "previous provider work", "still serving unchanged")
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
		_, err := f.app().RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
		if err == nil {
			t.Fatal("RestartDetailed() expected stop failure")
		}
		requireContains(t, err.Error(), "restart provider travel failed during activation", "stop reported error after exit", "recovery", "rollback succeeded", "previous provider work", "generation 0000001")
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
	})
}

func TestRestartRefusesMismatchedRecordedProcessIdentity(t *testing.T) {
	f := newSwitchFixture(t)
	record, oldInst := saveRunningWork(t, f)
	useUniqueLaunches(f)
	f.process.checkHook = func(inst mihomo.Instance) (platform.ProcessIdentity, error) {
		return platform.ProcessIdentity{}, mihomo.ErrIdentityMismatch
	}
	_, err := f.app().RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
	if err == nil {
		t.Fatal("RestartDetailed() expected identity conflict")
	}
	requireContains(t, err.Error(), "process conflict", "identity", "refusing to adopt or signal")
	if f.process.validateCalls != 0 || f.process.launchCalls != 0 || f.process.stopCalls != 0 {
		t.Errorf("process calls validate=%d launch=%d stop=%d, want none", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
	}
	loaded, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, record) || loaded.Instance.PID != oldInst.PID {
		t.Errorf("state = %#v, want unchanged %#v", loaded, record)
	}
	assertNoPending(t, f)
}

func TestRestartFromStoppedActivationAndCommitFailuresLeaveStopped(t *testing.T) {
	t.Run("health failure after launch", func(t *testing.T) {
		f := newSwitchFixture(t)
		useUniqueLaunches(f)
		initial := state.Record{Version: state.Version, SelectedProvider: "work"}
		if err := state.Save(f.paths.StateDir, initial); err != nil {
			t.Fatal(err)
		}
		f.healthCheck = failProviderHealth("work")
		_, err := f.app().RestartDetailed(context.Background(), StartOptions{})
		if err == nil {
			t.Fatal("RestartDetailed() expected health failure")
		}
		requireContains(t, err.Error(), "restart provider work failed during activation", "startup readiness failed for provider work", "recovery", "failed start left stopped", "previous selection work and deployment left unchanged")
		if f.process.launchCalls != 1 || f.process.stopCalls != 1 {
			t.Errorf("process calls launch=%d stop=%d, want 1/1", f.process.launchCalls, f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, initial) {
			t.Errorf("state after failed restart = %#v, want %#v", loaded, initial)
		}
		assertNoPending(t, f)
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("generations after failed restart = %v, want none", entries)
		}
	})

	t.Run("commit failure", func(t *testing.T) {
		f := newSwitchFixture(t)
		useUniqueLaunches(f)
		initial := state.Record{Version: state.Version, SelectedProvider: "work"}
		if err := state.Save(f.paths.StateDir, initial); err != nil {
			t.Fatal(err)
		}
		a := f.app()
		a.persistState = func(string, state.Record) error {
			return errors.New("disk full")
		}
		_, err := a.RestartDetailed(context.Background(), StartOptions{})
		if err == nil {
			t.Fatal("RestartDetailed() expected commit failure")
		}
		requireContains(t, err.Error(), "restart provider work failed during commit", "commit deployment state", "disk full", "recovery", "failed start left stopped")
		if f.process.launchCalls != 1 || f.process.stopCalls != 1 {
			t.Errorf("process calls launch=%d stop=%d, want 1/1", f.process.launchCalls, f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, initial) {
			t.Errorf("state after commit failure = %#v, want %#v", loaded, initial)
		}
		assertNoPending(t, f)
		entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("generations after commit failure = %v, want none", entries)
		}
	})
}

func TestRestartPendingJournalFailureKeepsPreviousOrReactivates(t *testing.T) {
	t.Run("initial pending save failure keeps previous serving", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, _ := saveRunningWork(t, f)
		useUniqueLaunches(f)
		a := f.app()
		a.persistPending = func(string, state.Pending) error {
			return errors.New("pending disk full")
		}
		_, err := a.RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
		if err == nil {
			t.Fatal("RestartDetailed() expected pending failure")
		}
		requireContains(t, err.Error(), "restart provider travel failed during preparation", "persist pending intent", "pending disk full", "recovery", "previous provider work", "running unchanged")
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
		_, err := a.RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
		if err == nil {
			t.Fatal("RestartDetailed() expected pending failure")
		}
		requireContains(t, err.Error(), "restart provider travel failed during activation", "persist launch intent", "pending write failed", "recovery", "rollback succeeded", "previous provider work", "generation 0000001")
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
	})
}

func TestRestartPendingClearFailureReportsCommittedDeployment(t *testing.T) {
	f := newSwitchFixture(t)
	saveRunningWork(t, f)
	useUniqueLaunches(f)
	a := f.app()
	a.discardPending = func(string) error {
		return errors.New("clear pending refused")
	}
	_, err := a.RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
	if err == nil {
		t.Fatal("RestartDetailed() expected post-commit cleanup failure")
	}
	requireContains(t, err.Error(), "restart provider travel failed while clearing pending state after commit", "clear pending refused", "recovery", "deployment generation 0000002 remains committed", "mio recover")
	if strings.Contains(err.Error(), "rollback unsuccessful") {
		t.Errorf("error misreported committed restart as rollback failure: %q", err.Error())
	}
	loaded, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.SelectedProvider != "work" || loaded.Deployment == nil || loaded.Deployment.Provider != "travel" || loaded.Deployment.Generation != "0000002" || loaded.Instance == nil || loaded.Instance.PID != 41001 {
		t.Errorf("state after committed cleanup failure = %#v", loaded)
	}
	if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || !exists {
		t.Errorf("pending exists=%v err=%v, want retained evidence", exists, err)
	}
}

func TestRestartRetainsManagedDNSOwnership(t *testing.T) {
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
	result, err := a.RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
	if err != nil {
		t.Fatalf("RestartDetailed() error = %v", err)
	}
	if len(dns.writes) != 1 {
		t.Errorf("restart rewrote DNS: %#v", dns.writes)
	}
	recordDNS := dnsRecordFromDisk(t, f)
	if recordDNS.Original.Mode != string(platform.DNSModeAutomatic) || recordDNS.Service != "Wi-Fi" {
		t.Errorf("DNS ownership after restart = %#v, want retained original", recordDNS)
	}
	var dnsPass bool
	for _, check := range result.Checks {
		if check.Name == "dns" && check.Status == health.StatusPass {
			dnsPass = true
		}
	}
	if !dnsPass {
		t.Errorf("restart checks = %#v, want passing dns check", result.Checks)
	}
	if _, err := a.StopDetailed(context.Background()); err != nil {
		t.Fatalf("StopDetailed() error = %v", err)
	}
	if len(dns.writes) != 2 {
		t.Errorf("DNS writes after stop = %#v, want restore write", dns.writes)
	}
	assertDNSValue(t, dns.values["Wi-Fi"], original)
}
