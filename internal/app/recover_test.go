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

	"github.com/GentleTomZerg/mio/internal/health"
	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/platform"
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

func TestRecoverCleanSystemIsSideEffectFree(t *testing.T) {
	t.Run("initialized clean state", func(t *testing.T) {
		f := newSwitchFixture(t)
		saveRunningWork(t, f)
		before := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
		result, err := f.app().RecoverDetailed(context.Background())
		if err != nil {
			t.Fatalf("RecoverDetailed() error = %v", err)
		}
		if result.Recovered {
			t.Errorf("RecoverDetailed() result = %#v, want clean", result)
		}
		after := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
		if !reflect.DeepEqual(before, after) {
			t.Errorf("clean recovery mutated files:\nbefore=%#v\nafter=%#v", before, after)
		}
		if f.process.launchCalls != 0 || f.process.stopCalls != 0 || f.process.validateCalls != 0 {
			t.Errorf("clean recovery touched process: validate=%d launch=%d stop=%d", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
		}
	})

	t.Run("missing state directory", func(t *testing.T) {
		f := newSwitchFixture(t)
		missing := filepath.Join(t.TempDir(), "never-created")
		f.paths.StateDir = missing
		if err := f.app().Recover(context.Background()); err != nil {
			t.Fatalf("Recover() error = %v", err)
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Errorf("clean recovery created state directory: %v", err)
		}
	})

	t.Run("repeated recovery", func(t *testing.T) {
		f := newSwitchFixture(t)
		saveRunningWork(t, f)
		a := f.app()
		if err := a.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		before := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
		if err := a.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		after := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
		if !reflect.DeepEqual(before, after) {
			t.Errorf("repeated clean recovery mutated files:\nbefore=%#v\nafter=%#v", before, after)
		}
	})
}

func TestRecoverNoLiveChangesKeepsPreviousDeploymentAndDiscardsCandidate(t *testing.T) {
	t.Run("interrupted running switch before replacement", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, inst := saveRunningWork(t, f)
		candidate := allocateDummyGeneration(t, f)
		writePending(t, f, state.Pending{
			Operation:         operationSwitch,
			Phase:             "prepared",
			WasRunning:        true,
			Previous:          record.Deployment.Generation,
			PreviousProvider:  record.Deployment.Provider,
			PreviousSelection: "work",
			Candidate:         candidate,
			CandidateProvider: "travel",
			IntendedSelection: "travel",
		})
		result, err := f.app().RecoverDetailed(context.Background())
		if err != nil {
			t.Fatalf("RecoverDetailed() error = %v", err)
		}
		if !result.Recovered || !strings.Contains(result.Action, "no live changes") {
			t.Errorf("result = %#v", result)
		}
		if f.process.stopCalls != 0 || f.process.launchCalls != 0 {
			t.Errorf("recovery touched process: stop=%d launch=%d", f.process.stopCalls, f.process.launchCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) || loaded.Instance == nil || loaded.Instance.PID != inst.PID {
			t.Errorf("state = %#v, want unchanged %#v", loaded, record)
		}
		assertNoPending(t, f)
		if readRuntimeExists(t, f, candidate) {
			t.Errorf("candidate generation %s was not discarded", candidate)
		}
		if !readRuntimeExists(t, f, record.Deployment.Generation) {
			t.Errorf("previous generation disappeared")
		}
	})

	t.Run("phase replacing with previous still running", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, _ := saveRunningWork(t, f)
		candidate := allocateDummyGeneration(t, f)
		writePending(t, f, state.Pending{
			Operation:         operationSwitch,
			Phase:             "replacing",
			WasRunning:        true,
			Previous:          record.Deployment.Generation,
			PreviousProvider:  "work",
			PreviousSelection: "work",
			Candidate:         candidate,
			CandidateProvider: "travel",
			IntendedSelection: "travel",
		})
		if err := f.app().Recover(context.Background()); err != nil {
			t.Fatalf("Recover() error = %v", err)
		}
		if f.process.stopCalls != 0 || f.process.launchCalls != 0 {
			t.Errorf("recovery touched process: stop=%d launch=%d", f.process.stopCalls, f.process.launchCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("state = %#v, want unchanged %#v", loaded, record)
		}
		assertNoPending(t, f)
		if readRuntimeExists(t, f, candidate) {
			t.Errorf("candidate generation was not discarded")
		}
	})

	t.Run("stopped switch never committed", func(t *testing.T) {
		f := newSwitchFixture(t)
		record := state.Record{Version: state.Version, SelectedProvider: "work"}
		saveRecord(t, f, record)
		candidate := allocateDummyGeneration(t, f)
		writePending(t, f, state.Pending{
			Operation:         operationSwitch,
			Phase:             "committing",
			WasRunning:        false,
			PreviousSelection: "work",
			Candidate:         candidate,
			CandidateProvider: "travel",
			IntendedSelection: "travel",
		})
		if err := f.app().Recover(context.Background()); err != nil {
			t.Fatalf("Recover() error = %v", err)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("state = %#v, want unchanged %#v", loaded, record)
		}
		if f.process.stopCalls != 0 || f.process.launchCalls != 0 {
			t.Errorf("recovery touched process: stop=%d launch=%d", f.process.stopCalls, f.process.launchCalls)
		}
		assertNoPending(t, f)
		if readRuntimeExists(t, f, candidate) {
			t.Errorf("candidate generation was not discarded")
		}
	})
}

func TestRecoverCommittedButUnjournaledConfirmsAndPrunes(t *testing.T) {
	t.Run("running switch", func(t *testing.T) {
		f := newSwitchFixture(t)
		obsolete := allocateDummyGeneration(t, f)
		previous := allocateDummyGeneration(t, f)
		candidate := allocateDummyGeneration(t, f)
		inst := mihomo.Instance{
			PID:        42000,
			StartedAt:  f.now,
			StartToken: "committed-token",
			Executable: "/stub/mihomo",
			Arguments:  []string{"-d", f.upstream, "-f", filepath.Join(f.paths.StateDir, "generations", candidate, "runtime.yaml")},
			UID:        os.Getuid(),
		}
		record := state.Record{
			Version:            state.Version,
			SelectedProvider:   "travel",
			Deployment:         &state.Deployment{Provider: "travel", Generation: candidate},
			PreviousGeneration: previous,
			Instance:           instanceToState(inst),
		}
		saveRecord(t, f, record)
		writePending(t, f, state.Pending{
			Operation:         operationSwitch,
			Phase:             "committing",
			WasRunning:        true,
			Previous:          previous,
			PreviousProvider:  "work",
			PreviousSelection: "work",
			Candidate:         candidate,
			CandidateProvider: "travel",
			IntendedSelection: "travel",
			Instance:          instanceToState(inst),
		})
		result, err := f.app().RecoverDetailed(context.Background())
		if err != nil {
			t.Fatalf("RecoverDetailed() error = %v", err)
		}
		if !result.Recovered || !strings.Contains(result.Action, "confirmed committed") {
			t.Errorf("result = %#v", result)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("committed state changed: %#v, want %#v", loaded, record)
		}
		assertNoPending(t, f)
		if !readRuntimeExists(t, f, candidate) || !readRuntimeExists(t, f, previous) {
			t.Errorf("committed or previous generation missing")
		}
		if readRuntimeExists(t, f, obsolete) {
			t.Errorf("unreferenced generation %s was not pruned", obsolete)
		}
		if f.process.launchCalls != 0 || f.process.stopCalls != 0 {
			t.Errorf("committed recovery repeated activation: launch=%d stop=%d", f.process.launchCalls, f.process.stopCalls)
		}
	})

	t.Run("stopped switch", func(t *testing.T) {
		f := newSwitchFixture(t)
		previous := allocateDummyGeneration(t, f)
		candidate := allocateDummyGeneration(t, f)
		record := state.Record{
			Version:            state.Version,
			SelectedProvider:   "travel",
			Deployment:         &state.Deployment{Provider: "travel", Generation: candidate},
			PreviousGeneration: previous,
		}
		saveRecord(t, f, record)
		writePending(t, f, state.Pending{
			Operation:         operationSwitch,
			Phase:             "committing",
			WasRunning:        false,
			Previous:          previous,
			PreviousProvider:  "work",
			PreviousSelection: "work",
			Candidate:         candidate,
			CandidateProvider: "travel",
			IntendedSelection: "travel",
		})
		if err := f.app().Recover(context.Background()); err != nil {
			t.Fatalf("Recover() error = %v", err)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("state = %#v, want unchanged %#v", loaded, record)
		}
		assertNoPending(t, f)
		if f.process.validateCalls != 0 || f.process.launchCalls != 0 || f.process.stopCalls != 0 {
			t.Errorf("stopped committed recovery touched process")
		}
	})
}

func TestRecoverUncommittedReplacementReactivatesPreviousAndPreservesSelection(t *testing.T) {
	f := newSwitchFixture(t)
	record, oldInst := saveRunningWork(t, f)
	candidate := allocateDummyGeneration(t, f)
	candidateInst := mihomo.Instance{
		PID:        43001,
		StartedAt:  f.now,
		StartToken: "candidate-token",
		Executable: "/stub/mihomo",
		Arguments:  []string{"-d", f.upstream, "-f", filepath.Join(f.paths.StateDir, "generations", candidate, "runtime.yaml")},
		UID:        os.Getuid(),
	}
	oldStopped := true
	f.process.checkHook = func(inst mihomo.Instance) (platform.ProcessIdentity, error) {
		if inst.PID == oldInst.PID && oldStopped {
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
	f.process.stopHook = func(context.Context, mihomo.Instance) error {
		return nil
	}
	useUniqueLaunches(f)
	writePending(t, f, state.Pending{
		Operation:         operationSwitch,
		Phase:             "activating",
		WasRunning:        true,
		Previous:          record.Deployment.Generation,
		PreviousProvider:  "work",
		PreviousSelection: "work",
		PreviousDNSOwned:  false,
		Candidate:         candidate,
		CandidateProvider: "travel",
		IntendedSelection: "travel",
		Instance:          instanceToState(candidateInst),
	})

	result, err := f.app().RecoverDetailed(context.Background())
	if err != nil {
		t.Fatalf("RecoverDetailed() error = %v", err)
	}
	if !result.Recovered || !strings.Contains(result.Action, "rolled back") {
		t.Errorf("result = %#v", result)
	}
	if f.process.stopCalls != 1 || len(f.process.stopped) != 1 || f.process.stopped[0].PID != candidateInst.PID {
		t.Errorf("stopped = %#v, want only verified candidate pid %d", f.process.stopped, candidateInst.PID)
	}
	if f.process.launchCalls != 1 {
		t.Errorf("launch calls = %d, want reactivation of previous generation", f.process.launchCalls)
	}
	loaded, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.SelectedProvider != "work" || loaded.Deployment == nil || loaded.Deployment.Provider != "work" || loaded.Deployment.Generation != record.Deployment.Generation || loaded.Instance == nil || loaded.Instance.PID == oldInst.PID {
		t.Errorf("state after rollback = %#v", loaded)
	}
	assertNoPending(t, f)
	if readRuntimeExists(t, f, candidate) {
		t.Errorf("candidate generation retained after rollback")
	}
	if !readRuntimeExists(t, f, record.Deployment.Generation) {
		t.Errorf("previous generation missing after rollback")
	}

	// Clean recovery after the rollback is a no-op.
	before := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
	if err := f.app().Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	after := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("second recovery mutated files")
	}
}

func TestRecoverUncommittedReplacementHonorsPreviousDNSOwnership(t *testing.T) {
	for _, previousOwned := range []bool{true, false} {
		name := "previous had no DNS ownership"
		if previousOwned {
			name = "previous owned managed DNS"
		}
		t.Run(name, func(t *testing.T) {
			original := platform.AutomaticDNS()
			dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": platform.ExplicitDNS("198.18.0.2")})
			f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
			previous := allocateDummyGeneration(t, f)
			candidate := allocateDummyGeneration(t, f)
			oldInst := mihomo.Instance{
				PID:        51000,
				StartedAt:  f.now.Add(-time.Hour),
				StartToken: "old-dns-token",
				Executable: "/stub/mihomo",
				Arguments:  []string{"-d", f.upstream, "-f", filepath.Join(f.paths.StateDir, "generations", previous, "runtime.yaml")},
				UID:        os.Getuid(),
			}
			record := state.Record{
				Version:          state.Version,
				SelectedProvider: "work",
				Deployment:       &state.Deployment{Provider: "work", Generation: previous},
				Instance:         instanceToState(oldInst),
			}
			saveRecord(t, f, record)
			candidateInst := mihomo.Instance{
				PID:        51001,
				StartedAt:  f.now,
				StartToken: "candidate-dns-token",
				Executable: "/stub/mihomo",
				Arguments:  []string{"-d", f.upstream, "-f", filepath.Join(f.paths.StateDir, "generations", candidate, "runtime.yaml")},
				UID:        os.Getuid(),
			}
			if err := state.SaveDNS(f.paths.StateDir, state.DNSRecord{
				Version:  state.Version,
				Service:  "Wi-Fi",
				Original: stateDNSValue(original),
				Applied:  stateDNSValue(platform.ExplicitDNS("198.18.0.2")),
			}); err != nil {
				t.Fatal(err)
			}
			writePending(t, f, state.Pending{
				Operation:         operationSwitch,
				Phase:             "activating",
				WasRunning:        true,
				Previous:          previous,
				PreviousProvider:  "work",
				PreviousSelection: "work",
				PreviousDNSOwned:  previousOwned,
				Candidate:         candidate,
				CandidateProvider: "travel",
				IntendedSelection: "travel",
				Instance:          instanceToState(candidateInst),
			})
			f.process.checkHook = func(inst mihomo.Instance) (platform.ProcessIdentity, error) {
				if inst.PID >= 52000 {
					return platform.ProcessIdentity{
						PID:        inst.PID,
						StartedAt:  inst.StartedAt,
						StartToken: inst.StartToken,
						Executable: inst.Executable,
						Arguments:  inst.Arguments,
						UID:        inst.UID,
					}, nil
				}
				return platform.ProcessIdentity{}, mihomo.ErrProcessExited
			}
			f.process.launchHook = func(_ context.Context, path string) (mihomo.Instance, error) {
				return mihomo.Instance{
					PID:        52001,
					StartedAt:  f.now,
					StartToken: "reactivated-dns-token",
					Executable: "/stub/mihomo",
					Arguments:  []string{"-d", f.upstream, "-f", path},
					UID:        os.Getuid(),
				}, nil
			}
			if err := f.app().Recover(context.Background()); err != nil {
				t.Fatalf("Recover() error = %v", err)
			}
			if previousOwned {
				assertDNSValue(t, dns.values["Wi-Fi"], platform.ExplicitDNS("198.18.0.2"))
				recordDNS, exists, err := state.LoadDNS(f.paths.StateDir)
				if err != nil || !exists {
					t.Fatalf("DNS ownership exists=%v err=%v, want retained", exists, err)
				}
				if recordDNS.Original.Mode != string(platform.DNSModeAutomatic) {
					t.Errorf("retained original DNS = %#v, want automatic", recordDNS)
				}
			} else {
				assertDNSValue(t, dns.values["Wi-Fi"], original)
				if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
					t.Errorf("dns.json exists=%v err=%v, want candidate ownership released", exists, err)
				}
			}
		})
	}
}

func TestRecoverFailedFirstStartStopsCandidateRestoresDNSAndLeavesStopped(t *testing.T) {
	t.Run("verified candidate and DNS", func(t *testing.T) {
		original := platform.AutomaticDNS()
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": platform.ExplicitDNS("198.18.0.2")})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		saveRecord(t, f, state.Record{Version: state.Version, SelectedProvider: "work"})
		candidate := allocateDummyGeneration(t, f)
		inst := mihomo.Instance{
			PID:        44001,
			StartedAt:  f.now,
			StartToken: "failed-start-token",
			Executable: "/stub/mihomo",
			Arguments:  []string{"-d", f.upstream, "-f", filepath.Join(f.paths.StateDir, "generations", candidate, "runtime.yaml")},
			UID:        os.Getuid(),
		}
		if err := state.SaveDNS(f.paths.StateDir, state.DNSRecord{
			Version:  state.Version,
			Service:  "Wi-Fi",
			Original: stateDNSValue(original),
			Applied:  stateDNSValue(platform.ExplicitDNS("198.18.0.2")),
		}); err != nil {
			t.Fatal(err)
		}
		writePending(t, f, state.Pending{
			Operation:         operationStart,
			Phase:             "activating",
			WasRunning:        false,
			PreviousSelection: "work",
			Candidate:         candidate,
			CandidateProvider: "work",
			IntendedSelection: "work",
			Instance:          instanceToState(inst),
		})
		result, err := f.app().RecoverDetailed(context.Background())
		if err != nil {
			t.Fatalf("RecoverDetailed() error = %v", err)
		}
		if !result.Recovered || !strings.Contains(result.Action, "failed first start") {
			t.Errorf("result = %#v", result)
		}
		if f.process.stopCalls != 1 || len(f.process.stopped) != 1 || f.process.stopped[0].PID != inst.PID {
			t.Errorf("stopped = %#v, want verified candidate only", f.process.stopped)
		}
		if f.process.launchCalls != 0 {
			t.Errorf("recovery launched a new process")
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.SelectedProvider != "work" || loaded.Deployment != nil || loaded.Instance != nil {
			t.Errorf("state after failed start recovery = %#v, want stopped unchanged", loaded)
		}
		assertDNSValue(t, dns.values["Wi-Fi"], original)
		if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
			t.Errorf("dns.json exists=%v err=%v, want cleared", exists, err)
		}
		assertNoPending(t, f)
		if readRuntimeExists(t, f, candidate) {
			t.Errorf("failed candidate generation was not removed")
		}
	})

	t.Run("candidate stop failure preserves evidence and restores DNS", func(t *testing.T) {
		original := platform.AutomaticDNS()
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": platform.ExplicitDNS("198.18.0.2")})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		candidate := allocateDummyGeneration(t, f)
		inst := mihomo.Instance{
			PID:        44002,
			StartedAt:  f.now,
			StartToken: "failed-start-token-2",
			Executable: "/stub/mihomo",
			Arguments:  []string{"-d", f.upstream, "-f", filepath.Join(f.paths.StateDir, "generations", candidate, "runtime.yaml")},
			UID:        os.Getuid(),
		}
		if err := state.SaveDNS(f.paths.StateDir, state.DNSRecord{
			Version:  state.Version,
			Service:  "Wi-Fi",
			Original: stateDNSValue(original),
			Applied:  stateDNSValue(platform.ExplicitDNS("198.18.0.2")),
		}); err != nil {
			t.Fatal(err)
		}
		writePending(t, f, state.Pending{
			Operation:         operationStart,
			Phase:             "activating",
			WasRunning:        false,
			PreviousSelection: "work",
			Candidate:         candidate,
			CandidateProvider: "work",
			Instance:          instanceToState(inst),
		})
		f.process.stopErr = errors.New("stop candidate refused")
		_, err := f.app().RecoverDetailed(context.Background())
		if err == nil {
			t.Fatal("RecoverDetailed() expected unresolved error")
		}
		requireContains(t, err.Error(), "unresolved", "stop candidate provider work", "stop candidate refused", "evidence", "doctor", "recover")
		if f.process.stopCalls != 1 || f.process.launchCalls != 0 {
			t.Errorf("process calls stop=%d launch=%d, want 1/0", f.process.stopCalls, f.process.launchCalls)
		}
		if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || !exists {
			t.Errorf("pending evidence exists=%v err=%v, want retained", exists, err)
		}
		if !readRuntimeExists(t, f, candidate) {
			t.Errorf("candidate generation removed despite failed recovery")
		}
		assertDNSValue(t, dns.values["Wi-Fi"], original)
		if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
			t.Errorf("DNS ownership record exists=%v err=%v, want restored and cleared", exists, err)
		}
	})
}

func TestRecoverInterruptedStopCompletesStopAndReconcilesDNS(t *testing.T) {
	t.Run("process still running", func(t *testing.T) {
		original := platform.AutomaticDNS()
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": platform.ExplicitDNS("198.18.0.2")})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		record, inst := saveRunningWork(t, f)
		if err := state.SaveDNS(f.paths.StateDir, state.DNSRecord{
			Version:  state.Version,
			Service:  "Wi-Fi",
			Original: stateDNSValue(original),
			Applied:  stateDNSValue(platform.ExplicitDNS("198.18.0.2")),
		}); err != nil {
			t.Fatal(err)
		}
		writePending(t, f, state.Pending{
			Operation:         "stop",
			Phase:             "stopping",
			WasRunning:        true,
			Previous:          record.Deployment.Generation,
			PreviousProvider:  record.Deployment.Provider,
			PreviousSelection: "work",
			Instance:          instanceToState(inst),
		})
		result, err := f.app().RecoverDetailed(context.Background())
		if err != nil {
			t.Fatalf("RecoverDetailed() error = %v", err)
		}
		if !result.Recovered || !strings.Contains(result.Action, "interrupted stop") {
			t.Errorf("result = %#v", result)
		}
		if f.process.stopCalls != 1 || f.process.stopped[0].PID != inst.PID {
			t.Errorf("stopped = %#v, want owned instance %d", f.process.stopped, inst.PID)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Instance != nil || loaded.Deployment == nil || loaded.Deployment.Generation != record.Deployment.Generation || loaded.SelectedProvider != "work" {
			t.Errorf("state after completed stop = %#v", loaded)
		}
		assertDNSValue(t, dns.values["Wi-Fi"], original)
		if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
			t.Errorf("dns.json exists=%v err=%v, want cleared", exists, err)
		}
		assertNoPending(t, f)
	})

	t.Run("process already exited", func(t *testing.T) {
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": platform.AutomaticDNS()})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		record, inst := saveRunningWork(t, f)
		writePending(t, f, state.Pending{
			Operation:         "stop",
			Phase:             "stopping",
			WasRunning:        true,
			Previous:          record.Deployment.Generation,
			PreviousProvider:  record.Deployment.Provider,
			PreviousSelection: "work",
			Instance:          instanceToState(inst),
		})
		f.process.checkErr = mihomo.ErrProcessExited
		if err := f.app().Recover(context.Background()); err != nil {
			t.Fatalf("Recover() error = %v", err)
		}
		if f.process.stopCalls != 0 {
			t.Errorf("stop calls = %d, want none for already exited process", f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Instance != nil || loaded.Deployment == nil {
			t.Errorf("state after exited stop recovery = %#v", loaded)
		}
		assertNoPending(t, f)
	})

	t.Run("ambiguous identity preserves evidence and restores DNS safely", func(t *testing.T) {
		original := platform.AutomaticDNS()
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": platform.ExplicitDNS("198.18.0.2")})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		record, inst := saveRunningWork(t, f)
		if err := state.SaveDNS(f.paths.StateDir, state.DNSRecord{
			Version:  state.Version,
			Service:  "Wi-Fi",
			Original: stateDNSValue(original),
			Applied:  stateDNSValue(platform.ExplicitDNS("198.18.0.2")),
		}); err != nil {
			t.Fatal(err)
		}
		writePending(t, f, state.Pending{
			Operation:         "stop",
			Phase:             "stopping",
			WasRunning:        true,
			Previous:          record.Deployment.Generation,
			PreviousProvider:  record.Deployment.Provider,
			PreviousSelection: "work",
			Instance:          instanceToState(inst),
		})
		f.process.checkErr = mihomo.ErrIdentityMismatch
		_, err := f.app().RecoverDetailed(context.Background())
		if err == nil {
			t.Fatal("RecoverDetailed() expected unresolved error")
		}
		requireContains(t, err.Error(), "unresolved", "ambiguous", "preserved", "doctor", "recover")
		if f.process.stopCalls != 0 {
			t.Errorf("ambiguous recovery signaled process %d times", f.process.stopCalls)
		}
		if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || !exists {
			t.Errorf("pending evidence exists=%v err=%v, want retained", exists, err)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("state = %#v, want unchanged %#v", loaded, record)
		}
		assertDNSValue(t, dns.values["Wi-Fi"], original)
		// Repeated recovery must not signal the ambiguous process either.
		_, err = f.app().RecoverDetailed(context.Background())
		if err == nil {
			t.Fatal("repeated recovery expected unresolved error")
		}
		if f.process.stopCalls != 0 {
			t.Errorf("repeated ambiguous recovery signaled process %d times", f.process.stopCalls)
		}
	})
}

func TestRecoverAmbiguousCandidateAndFailedRollbackPreserveEvidence(t *testing.T) {
	t.Run("ambiguous candidate identity", func(t *testing.T) {
		original := platform.AutomaticDNS()
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": platform.ExplicitDNS("198.18.0.2")})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		record, _ := saveRunningWork(t, f)
		candidate := allocateDummyGeneration(t, f)
		candidateInst := mihomo.Instance{
			PID:        45001,
			StartedAt:  f.now,
			StartToken: "ambiguous-token",
			Executable: "/stub/mihomo",
			Arguments:  []string{"-d", f.upstream, "-f", filepath.Join(f.paths.StateDir, "generations", candidate, "runtime.yaml")},
			UID:        os.Getuid(),
		}
		if err := state.SaveDNS(f.paths.StateDir, state.DNSRecord{
			Version:  state.Version,
			Service:  "Wi-Fi",
			Original: stateDNSValue(original),
			Applied:  stateDNSValue(platform.ExplicitDNS("198.18.0.2")),
		}); err != nil {
			t.Fatal(err)
		}
		writePending(t, f, state.Pending{
			Operation:         operationSwitch,
			Phase:             "activating",
			WasRunning:        true,
			Previous:          record.Deployment.Generation,
			PreviousProvider:  "work",
			PreviousSelection: "work",
			Candidate:         candidate,
			CandidateProvider: "travel",
			IntendedSelection: "travel",
			Instance:          instanceToState(candidateInst),
		})
		f.process.checkHook = func(inst mihomo.Instance) (platform.ProcessIdentity, error) {
			if inst.PID == candidateInst.PID {
				return platform.ProcessIdentity{}, mihomo.ErrIdentityMismatch
			}
			return platform.ProcessIdentity{}, mihomo.ErrProcessExited
		}
		_, err := f.app().RecoverDetailed(context.Background())
		if err == nil {
			t.Fatal("RecoverDetailed() expected unresolved error")
		}
		requireContains(t, err.Error(), "unresolved", "ambiguous", "preserved", "doctor", "recover")
		if f.process.stopCalls != 0 || f.process.launchCalls != 0 {
			t.Errorf("ambiguous recovery stopped/launched: stop=%d launch=%d", f.process.stopCalls, f.process.launchCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("state = %#v, want unchanged %#v", loaded, record)
		}
		if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || !exists {
			t.Errorf("pending evidence exists=%v err=%v, want retained", exists, err)
		}
		if !readRuntimeExists(t, f, candidate) || !readRuntimeExists(t, f, record.Deployment.Generation) {
			t.Errorf("generations not preserved")
		}
		assertDNSValue(t, dns.values["Wi-Fi"], original)
		if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
			t.Errorf("dns.json exists=%v err=%v, want safely restored", exists, err)
		}
		// Repeated recover stays read-only with respect to the process.
		if _, err := f.app().RecoverDetailed(context.Background()); err == nil {
			t.Fatal("repeated recovery expected unresolved error")
		}
		if f.process.stopCalls != 0 || f.process.launchCalls != 0 {
			t.Errorf("repeated ambiguous recovery was destructive: stop=%d launch=%d", f.process.stopCalls, f.process.launchCalls)
		}
	})

	t.Run("failed rollback relaunch", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, oldInst := saveRunningWork(t, f)
		candidate := allocateDummyGeneration(t, f)
		candidateInst := mihomo.Instance{
			PID:        45002,
			StartedAt:  f.now,
			StartToken: "candidate-2",
			Executable: "/stub/mihomo",
			Arguments:  []string{"-d", f.upstream, "-f", filepath.Join(f.paths.StateDir, "generations", candidate, "runtime.yaml")},
			UID:        os.Getuid(),
		}
		f.process.checkHook = func(inst mihomo.Instance) (platform.ProcessIdentity, error) {
			if inst.PID == candidateInst.PID {
				return platform.ProcessIdentity{}, mihomo.ErrProcessExited
			}
			if inst.PID == oldInst.PID {
				return platform.ProcessIdentity{}, mihomo.ErrProcessExited
			}
			return platform.ProcessIdentity{}, mihomo.ErrProcessExited
		}
		f.process.launchHook = func(_ context.Context, path string) (mihomo.Instance, error) {
			if strings.Contains(path, candidate) {
				return mihomo.Instance{}, errors.New("should not launch candidate")
			}
			return mihomo.Instance{}, errors.New("rollback relaunch refused")
		}
		writePending(t, f, state.Pending{
			Operation:         operationSwitch,
			Phase:             "activating",
			WasRunning:        true,
			Previous:          record.Deployment.Generation,
			PreviousProvider:  "work",
			PreviousSelection: "work",
			Candidate:         candidate,
			CandidateProvider: "travel",
			IntendedSelection: "travel",
			Instance:          instanceToState(candidateInst),
		})
		_, err := f.app().RecoverDetailed(context.Background())
		if err == nil {
			t.Fatal("RecoverDetailed() expected unresolved rollback error")
		}
		requireContains(t, err.Error(), "unresolved", "rollback relaunch refused", "preserved", "doctor", "recover")
		if f.process.stopCalls != 0 {
			t.Errorf("exited candidate was signaled")
		}
		if f.process.launchCalls != 1 {
			t.Errorf("launch calls = %d, want one attempted previous reactivation", f.process.launchCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, record) {
			t.Errorf("state = %#v, want unchanged %#v", loaded, record)
		}
		if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || !exists {
			t.Errorf("pending evidence exists=%v err=%v, want retained", exists, err)
		}
		if !readRuntimeExists(t, f, candidate) || !readRuntimeExists(t, f, record.Deployment.Generation) {
			t.Errorf("generations not preserved")
		}
	})
}

func TestRecoverObservesCandidateFromDurableLaunchIntent(t *testing.T) {
	f := newSwitchFixture(t)
	saveRecord(t, f, state.Record{Version: state.Version, SelectedProvider: "work"})
	candidate := allocateDummyGeneration(t, f)
	inst := mihomo.Instance{
		PID:        46001,
		StartedAt:  f.now,
		StartToken: "located-token",
		Executable: "/stub/mihomo",
		Arguments:  []string{"-d", f.upstream, "-f", filepath.Join(f.paths.StateDir, "generations", candidate, "runtime.yaml")},
		UID:        os.Getuid(),
	}
	f.process.locateHook = func(_ context.Context, runtimePath string) ([]mihomo.Instance, error) {
		if strings.Contains(runtimePath, candidate) {
			return []mihomo.Instance{inst}, nil
		}
		return nil, nil
	}
	writePending(t, f, state.Pending{
		Operation:         operationStart,
		Phase:             "launching",
		WasRunning:        false,
		PreviousSelection: "work",
		Candidate:         candidate,
		CandidateProvider: "work",
	})
	var observed *state.Instance
	f.process.stopHook = func(_ context.Context, got mihomo.Instance) error {
		pending, exists, err := state.LoadPending(f.paths.StateDir)
		if err != nil || !exists {
			t.Fatalf("pending during stop exists=%v err=%v", exists, err)
		}
		observed = pending.Instance
		if got.PID != inst.PID {
			t.Errorf("stop pid = %d, want %d", got.PID, inst.PID)
		}
		return nil
	}
	if err := f.app().Recover(context.Background()); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if observed == nil || observed.PID != inst.PID || observed.StartToken != inst.StartToken {
		t.Errorf("observed pending identity = %#v, want persisted candidate identity", observed)
	}
	if f.process.stopCalls != 1 {
		t.Errorf("stop calls = %d, want 1", f.process.stopCalls)
	}
	assertNoPending(t, f)
	if readRuntimeExists(t, f, candidate) {
		t.Errorf("candidate generation retained after failed start recovery")
	}

	// Multiple live children matching one candidate are ambiguous.
	ambiguousCandidate := allocateDummyGeneration(t, f)
	writePending(t, f, state.Pending{
		Operation:         operationStart,
		Phase:             "launching",
		WasRunning:        false,
		Candidate:         ambiguousCandidate,
		CandidateProvider: "work",
	})
	f.process.locateHook = func(context.Context, string) ([]mihomo.Instance, error) {
		return []mihomo.Instance{inst, inst}, nil
	}
	if _, err := f.app().RecoverDetailed(context.Background()); err == nil {
		t.Fatal("multiple located candidates expected unresolved error")
	}
	if f.process.stopCalls != 1 {
		t.Errorf("ambiguous locate signaled a process")
	}
	if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || !exists {
		t.Errorf("pending evidence exists=%v err=%v, want retained", exists, err)
	}
}

func TestMutationsAutomaticallyReconcilePendingWork(t *testing.T) {
	t.Run("start finishes no-live-change interruption", func(t *testing.T) {
		f := newSwitchFixture(t)
		saveRecord(t, f, state.Record{Version: state.Version, SelectedProvider: "work"})
		staleCandidate := allocateDummyGeneration(t, f)
		writePending(t, f, state.Pending{
			Operation:         operationStart,
			Phase:             "prepared",
			WasRunning:        false,
			PreviousSelection: "work",
			Candidate:         staleCandidate,
			CandidateProvider: "work",
		})
		useUniqueLaunches(f)
		result, err := f.app().StartDetailed(context.Background(), StartOptions{})
		if err != nil {
			t.Fatalf("StartDetailed() error = %v", err)
		}
		if result.Generation != "0000001" || result.Provider != "work" {
			t.Errorf("start result = %#v, want fresh generation after recovery", result)
		}
		assertNoPending(t, f)
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Deployment == nil || loaded.Deployment.Generation != result.Generation || loaded.Instance == nil {
			t.Errorf("state after start = %#v", loaded)
		}
	})

	t.Run("switch finishes committed unjournaled work before new mutation", func(t *testing.T) {
		f := newSwitchFixture(t)
		useUniqueLaunches(f)
		previous := allocateDummyGeneration(t, f)
		candidate := allocateDummyGeneration(t, f)
		inst := mihomo.Instance{
			PID:        47001,
			StartedAt:  f.now,
			StartToken: "committed-token",
			Executable: "/stub/mihomo",
			Arguments:  []string{"-d", f.upstream, "-f", filepath.Join(f.paths.StateDir, "generations", candidate, "runtime.yaml")},
			UID:        os.Getuid(),
		}
		record := state.Record{
			Version:            state.Version,
			SelectedProvider:   "travel",
			Deployment:         &state.Deployment{Provider: "travel", Generation: candidate},
			PreviousGeneration: previous,
			Instance:           instanceToState(inst),
		}
		saveRecord(t, f, record)
		writePending(t, f, state.Pending{
			Operation:         operationSwitch,
			Phase:             "committing",
			WasRunning:        true,
			Previous:          previous,
			PreviousProvider:  "work",
			PreviousSelection: "work",
			Candidate:         candidate,
			CandidateProvider: "travel",
			IntendedSelection: "travel",
			Instance:          instanceToState(inst),
		})
		// The first mutation only reconciles and then switches back to work.
		result, err := f.app().SwitchDetailed(context.Background(), "work")
		if err != nil {
			t.Fatalf("SwitchDetailed() error = %v", err)
		}
		if result.Provider != "work" || result.Generation != "0000003" {
			t.Errorf("switch result = %#v", result)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.SelectedProvider != "work" || loaded.Deployment.Provider != "work" {
			t.Errorf("state after reconciled switch = %#v", loaded)
		}
		assertNoPending(t, f)
	})

	t.Run("stop finishes interrupted stop before stopping", func(t *testing.T) {
		f := newSwitchFixture(t)
		record, inst := saveRunningWork(t, f)
		writePending(t, f, state.Pending{
			Operation:         "stop",
			Phase:             "stopping",
			WasRunning:        true,
			Previous:          record.Deployment.Generation,
			PreviousProvider:  record.Deployment.Provider,
			PreviousSelection: "work",
			Instance:          instanceToState(inst),
		})
		result, err := f.app().StopDetailed(context.Background())
		if err != nil {
			t.Fatalf("StopDetailed() error = %v", err)
		}
		if !result.AlreadyStopped {
			t.Errorf("stop result = %#v, want already stopped after recovery", result)
		}
		if f.process.stopCalls != 1 {
			t.Errorf("stop calls = %d, want one recovery stop", f.process.stopCalls)
		}
		loaded, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Instance != nil {
			t.Errorf("state after stop = %#v", loaded)
		}
		assertNoPending(t, f)
	})
}

func TestMutationRejectsUnresolvedPendingWorkWithoutDestructiveRetry(t *testing.T) {
	f := newSwitchFixture(t)
	record, _ := saveRunningWork(t, f)
	candidate := allocateDummyGeneration(t, f)
	candidateInst := mihomo.Instance{
		PID:        48001,
		StartedAt:  f.now,
		StartToken: "ambiguous-mutation-token",
		Executable: "/stub/mihomo",
		Arguments:  []string{"-d", f.upstream, "-f", filepath.Join(f.paths.StateDir, "generations", candidate, "runtime.yaml")},
		UID:        os.Getuid(),
	}
	writePending(t, f, state.Pending{
		Operation:         operationSwitch,
		Phase:             "activating",
		WasRunning:        true,
		Previous:          record.Deployment.Generation,
		PreviousProvider:  "work",
		PreviousSelection: "work",
		Candidate:         candidate,
		CandidateProvider: "travel",
		IntendedSelection: "travel",
		Instance:          instanceToState(candidateInst),
	})
	f.process.checkHook = func(inst mihomo.Instance) (platform.ProcessIdentity, error) {
		if inst.PID == candidateInst.PID {
			return platform.ProcessIdentity{}, mihomo.ErrIdentityMismatch
		}
		return platform.ProcessIdentity{}, mihomo.ErrProcessExited
	}
	_, err := f.app().SwitchDetailed(context.Background(), "work")
	if err == nil {
		t.Fatal("SwitchDetailed() expected unresolved recovery error")
	}
	requireContains(t, err.Error(), "unresolved", "ambiguous", "doctor", "recover")
	if f.process.stopCalls != 0 || f.process.launchCalls != 0 || f.process.validateCalls != 0 {
		t.Errorf("mutation retried destructively: validate=%d launch=%d stop=%d", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
	}
	loaded, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, record) {
		t.Errorf("state = %#v, want unchanged %#v", loaded, record)
	}
	if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || !exists {
		t.Errorf("pending evidence exists=%v err=%v, want retained", exists, err)
	}
}

func TestStartDoubleFailurePreservesOriginalAndCleanupErrors(t *testing.T) {
	f := newSwitchFixture(t)
	saveRecord(t, f, state.Record{Version: state.Version, SelectedProvider: "work"})
	useUniqueLaunches(f)
	f.healthCheck = func(context.Context, health.Target) health.Result {
		return health.Result{Checks: []health.CheckResult{
			{Name: "process", Status: health.StatusPass, Detail: "owned process alive"},
			{Name: "controller", Status: health.StatusPass, Detail: "ready"},
			{Name: "provider", Status: health.StatusFail, Detail: "provider not loaded"},
		}}
	}
	f.process.stopErr = errors.New("stop candidate refused")
	_, err := f.app().StartDetailed(context.Background(), StartOptions{})
	if err == nil {
		t.Fatal("StartDetailed() expected double failure")
	}
	requireContains(t, err.Error(), "startup readiness failed for provider work", "provider not loaded", "stop candidate refused", "recovery evidence retained", "doctor", "recover")
	if strings.Count(err.Error(), "provider not loaded") != 1 {
		t.Errorf("original failure duplicated or lost: %q", err.Error())
	}
	if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || !exists {
		t.Errorf("pending evidence exists=%v err=%v, want retained", exists, err)
	}
	if f.process.launchCalls != 1 {
		t.Errorf("launch calls = %d, want 1", f.process.launchCalls)
	}
	entries, err := os.ReadDir(filepath.Join(f.paths.StateDir, "generations"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("candidate generation not preserved after double failure: %v", entries)
	}
}
