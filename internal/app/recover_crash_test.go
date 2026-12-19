package app

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
)

type crashPanic struct{}

type liveTracker struct {
	live map[int]mihomo.Instance
}

func attachLiveTracker(f *appFixture, initial ...mihomo.Instance) *liveTracker {
	tracker := &liveTracker{live: make(map[int]mihomo.Instance)}
	for _, inst := range initial {
		tracker.live[inst.PID] = inst
	}
	f.process.launchHook = func(_ context.Context, path string) (mihomo.Instance, error) {
		inst := newSwitchInstance(f, path)
		tracker.live[inst.PID] = inst
		return inst, nil
	}
	f.process.stopHook = func(_ context.Context, inst mihomo.Instance) error {
		delete(tracker.live, inst.PID)
		return nil
	}
	f.process.checkHook = func(inst mihomo.Instance) (platform.ProcessIdentity, error) {
		live, ok := tracker.live[inst.PID]
		if !ok || live.StartToken != inst.StartToken {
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
	return tracker
}

type crashSite struct {
	kind  string
	count int
	after bool
}

func countDurableWrites(t *testing.T, setup func() (*appFixture, *liveTracker), op func(*App) error) map[string]int {
	t.Helper()
	f, _ := setup()
	a := f.app()
	counts := make(map[string]int)
	a.persistPending = func(stateDir string, pending state.Pending) error {
		counts["pending"]++
		return state.SavePending(stateDir, pending)
	}
	a.persistState = func(stateDir string, record state.Record) error {
		counts["state"]++
		return state.Save(stateDir, record)
	}
	a.discardPending = func(stateDir string) error {
		counts["clear"]++
		return state.ClearPending(stateDir)
	}
	a.persistDNS = func(stateDir string, record state.DNSRecord) error {
		counts["dns"]++
		return state.SaveDNS(stateDir, record)
	}
	a.discardDNS = func(stateDir string) error {
		counts["dns-clear"]++
		return state.ClearDNS(stateDir)
	}
	if err := op(a); err != nil {
		t.Fatalf("dry-run operation failed: %v", err)
	}
	return counts
}

func runCrashInjected(t *testing.T, setup func() (*appFixture, *liveTracker), op func(*App) error, site crashSite) (*appFixture, *liveTracker, bool) {
	t.Helper()
	f, tracker := setup()
	a := f.app()
	counts := make(map[string]int)
	inject := func(kind string, write func() error) error {
		counts[kind]++
		if counts[kind] == site.count && !site.after {
			panic(crashPanic{})
		}
		if err := write(); err != nil {
			return err
		}
		if counts[kind] == site.count && site.after {
			panic(crashPanic{})
		}
		return nil
	}
	a.persistPending = func(stateDir string, pending state.Pending) error {
		return inject("pending", func() error { return state.SavePending(stateDir, pending) })
	}
	a.persistState = func(stateDir string, record state.Record) error {
		return inject("state", func() error { return state.Save(stateDir, record) })
	}
	a.discardPending = func(stateDir string) error {
		return inject("clear", func() error { return state.ClearPending(stateDir) })
	}
	a.persistDNS = func(stateDir string, record state.DNSRecord) error {
		return inject("dns", func() error { return state.SaveDNS(stateDir, record) })
	}
	a.discardDNS = func(stateDir string) error {
		return inject("dns-clear", func() error { return state.ClearDNS(stateDir) })
	}
	crashed := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(crashPanic); !ok {
					panic(r)
				}
				crashed = true
			}
		}()
		_ = op(a)
	}()
	return f, tracker, crashed
}

func TestCrashInjectionAroundEveryDurableWriteAllowsRecovery(t *testing.T) {
	runningSwitchSetup := func() (*appFixture, *liveTracker) {
		f := newSwitchFixture(t)
		_, oldInst := saveRunningWork(t, f)
		tracker := attachLiveTracker(f, oldInst)
		return f, tracker
	}
	runningSwitchOp := func(a *App) error {
		_, err := a.SwitchDetailed(context.Background(), "travel")
		return err
	}
	stoppedStartSetup := func() (*appFixture, *liveTracker) {
		f := newSwitchFixture(t)
		saveRecord(t, f, state.Record{Version: state.Version, SelectedProvider: "work"})
		tracker := attachLiveTracker(f)
		return f, tracker
	}
	stoppedStartOp := func(a *App) error {
		_, err := a.StartDetailed(context.Background(), StartOptions{})
		return err
	}
	stoppedSwitchSetup := func() (*appFixture, *liveTracker) {
		f := newSwitchFixture(t)
		saveRecord(t, f, state.Record{Version: state.Version, SelectedProvider: "work"})
		tracker := attachLiveTracker(f)
		return f, tracker
	}
	stoppedSwitchOp := func(a *App) error {
		_, err := a.SwitchDetailed(context.Background(), "travel")
		return err
	}
	stoppedRestartOp := func(a *App) error {
		_, err := a.RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
		return err
	}
	managedDNSStartSetup := func() (*appFixture, *liveTracker) {
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": platform.AutomaticDNS()})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		tracker := attachLiveTracker(f)
		return f, tracker
	}
	managedDNSStopSetup := func() (*appFixture, *liveTracker) {
		original := platform.AutomaticDNS()
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": platform.ExplicitDNS("198.18.0.2")})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		_, inst := saveRunningWork(t, f)
		if err := state.SaveDNS(f.paths.StateDir, state.DNSRecord{
			Version:  state.Version,
			Service:  "Wi-Fi",
			Original: stateDNSValue(original),
			Applied:  stateDNSValue(platform.ExplicitDNS("198.18.0.2")),
		}); err != nil {
			t.Fatal(err)
		}
		tracker := attachLiveTracker(f, inst)
		return f, tracker
	}
	managedDNSStopOp := func(a *App) error {
		_, err := a.StopDetailed(context.Background())
		return err
	}
	validateGeneric := func(t *testing.T, f *appFixture, tracker *liveTracker, wantSelection string, allowedProviders ...string) {
		t.Helper()
		record, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if record.SelectedProvider != wantSelection && wantSelection != "" {
			t.Errorf("selected provider = %q, want %q", record.SelectedProvider, wantSelection)
		}
		if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || exists {
			t.Errorf("pending exists=%v err=%v after recovery, want cleared", exists, err)
		}
		if len(tracker.live) > 1 {
			t.Errorf("more than one live process after recovery: %#v", tracker.live)
		}
		if record.Instance != nil {
			live, ok := tracker.live[record.Instance.PID]
			if !ok {
				t.Errorf("recorded instance pid %d is not live: %#v", record.Instance.PID, tracker.live)
			} else if live.StartToken != record.Instance.StartToken {
				t.Errorf("recorded token %q != live token %q", record.Instance.StartToken, live.StartToken)
			}
			if record.Deployment == nil || !readRuntimeExists(t, f, record.Deployment.Generation) {
				t.Errorf("recorded deployment missing runtime: %#v", record.Deployment)
			}
		} else if len(tracker.live) != 0 {
			t.Errorf("stopped state has live process: %#v", tracker.live)
		}
		if record.Deployment != nil && len(allowedProviders) > 0 {
			found := false
			for _, provider := range allowedProviders {
				if record.Deployment.Provider == provider {
					found = true
				}
			}
			if !found {
				t.Errorf("deployment provider = %q, want one of %v", record.Deployment.Provider, allowedProviders)
			}
		}
		// Repeating recovery after resolution must remain side-effect free.
		before := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
		if err := f.app().Recover(context.Background()); err != nil {
			t.Fatalf("clean repeated recovery error = %v", err)
		}
		after := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
		if !reflect.DeepEqual(before, after) {
			t.Errorf("repeated recovery mutated files:\nbefore=%#v\nafter=%#v", before, after)
		}
	}

	scenarios := []struct {
		name          string
		setup         func() (*appFixture, *liveTracker)
		op            func(*App) error
		wantSelection string
		providers     []string
	}{
		{
			name:          "running switch",
			setup:         runningSwitchSetup,
			op:            runningSwitchOp,
			wantSelection: "",
			providers:     []string{"work", "travel"},
		},
		{
			name:          "stopped start",
			setup:         stoppedStartSetup,
			op:            stoppedStartOp,
			wantSelection: "work",
			providers:     []string{"work"},
		},
		{
			name:          "stopped switch",
			setup:         stoppedSwitchSetup,
			op:            stoppedSwitchOp,
			wantSelection: "",
			providers:     []string{"work", "travel"},
		},
		{
			name:          "restart from stopped temporary provider",
			setup:         stoppedStartSetup,
			op:            stoppedRestartOp,
			wantSelection: "work",
			providers:     []string{"work", "travel"},
		},
		{
			name:          "managed DNS first start",
			setup:         managedDNSStartSetup,
			op:            stoppedStartOp,
			wantSelection: "work",
			providers:     []string{"work"},
		},
		{
			name:          "managed DNS stop",
			setup:         managedDNSStopSetup,
			op:            managedDNSStopOp,
			wantSelection: "work",
			providers:     []string{"work"},
		},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			counts := countDurableWrites(t, scenario.setup, scenario.op)
			kinds := []string{"pending", "state", "clear", "dns", "dns-clear"}
			for _, kind := range kinds {
				for count := 1; count <= counts[kind]; count++ {
					for _, after := range []bool{false, true} {
						site := crashSite{kind: kind, count: count, after: after}
						name := kind + "-" + strconv.Itoa(count)
						if after {
							name += "-after"
						} else {
							name += "-before"
						}
						t.Run(name, func(t *testing.T) {
							f, tracker, crashed := runCrashInjected(t, scenario.setup, scenario.op, site)
							if !crashed {
								t.Fatalf("crash was not injected at %#v", site)
							}
							if err := f.app().Recover(context.Background()); err != nil {
								t.Fatalf("Recover() after crash at %#v error = %v", site, err)
							}
							validateGeneric(t, f, tracker, scenario.wantSelection, scenario.providers...)
							record, err := state.Load(f.paths.StateDir)
							if err != nil {
								t.Fatal(err)
							}
							if scenario.name == "running switch" {
								if record.Deployment == nil {
									t.Errorf("running switch recovery lost deployment")
								} else {
									if record.Deployment.Provider == "travel" && record.SelectedProvider != "travel" {
										t.Errorf("committed travel deployment but selection = %q", record.SelectedProvider)
									}
									if record.Deployment.Provider == "work" && record.SelectedProvider != "work" {
										t.Errorf("rolled back work deployment but selection = %q", record.SelectedProvider)
									}
								}
							}
							if scenario.name == "stopped switch" {
								if record.Deployment == nil && record.SelectedProvider != "work" {
									t.Errorf("uncommitted stopped switch changed selection = %q", record.SelectedProvider)
								}
								if record.Deployment != nil && (record.Deployment.Provider != "travel" || record.SelectedProvider != "travel") {
									t.Errorf("committed stopped switch state = %#v", record)
								}
							}
						})
					}
				}
			}
		})
	}
}

func TestCrashInjectionAroundInterruptedStopWrites(t *testing.T) {
	setup := func() (*appFixture, *liveTracker) {
		f := newSwitchFixture(t)
		_, inst := saveRunningWork(t, f)
		tracker := attachLiveTracker(f, inst)
		return f, tracker
	}
	op := func(a *App) error {
		_, err := a.StopDetailed(context.Background())
		return err
	}
	counts := countDurableWrites(t, setup, op)
	if counts["pending"] == 0 || counts["state"] == 0 || counts["clear"] == 0 {
		t.Fatalf("unexpected stop write counts: %#v", counts)
	}
	for _, kind := range []string{"pending", "state", "clear"} {
		for count := 1; count <= counts[kind]; count++ {
			for _, after := range []bool{false, true} {
				site := crashSite{kind: kind, count: count, after: after}
				t.Run(kind+"-"+strconv.Itoa(count)+"-"+map[bool]string{false: "before", true: "after"}[after], func(t *testing.T) {
					f, tracker, crashed := runCrashInjected(t, setup, op, site)
					if !crashed {
						t.Fatalf("crash was not injected at %#v", site)
					}
					if err := f.app().Recover(context.Background()); err != nil {
						t.Fatalf("Recover() after crash at %#v error = %v", site, err)
					}
					record, err := state.Load(f.paths.StateDir)
					if err != nil {
						t.Fatal(err)
					}
					if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || exists {
						t.Errorf("pending exists=%v err=%v after recovery", exists, err)
					}
					if record.Deployment == nil || record.SelectedProvider != "work" {
						t.Errorf("stop recovery lost deployment or selection: %#v", record)
					}
					if record.Instance != nil {
						if _, ok := tracker.live[record.Instance.PID]; !ok {
							t.Errorf("recorded instance is not live: %#v live=%#v", record.Instance, tracker.live)
						}
					} else if len(tracker.live) != 0 {
						t.Errorf("stop recovery left live process: %#v", tracker.live)
					}
					before := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
					if err := f.app().Recover(context.Background()); err != nil {
						t.Fatal(err)
					}
					after := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
					if !reflect.DeepEqual(before, after) {
						t.Errorf("repeated recovery mutated files")
					}
				})
			}
		}
	}
}

func TestRepeatedRecoveryAfterUnresolvedEvidenceIsStable(t *testing.T) {
	f := newSwitchFixture(t)
	record, _ := saveRunningWork(t, f)
	candidate := allocateDummyGeneration(t, f)
	candidateInst := mihomo.Instance{
		PID:        49001,
		StartedAt:  time.Now().UTC(),
		StartToken: "stable-token",
		Executable: "/stub/mihomo",
		Arguments:  []string{"-d", f.upstream, "-f", "/tmp/runtime.yaml"},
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
	f.process.checkHook = func(mihomo.Instance) (platform.ProcessIdentity, error) {
		return platform.ProcessIdentity{}, errors.New("inspection permission denied")
	}
	a := f.app()
	before := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
	for i := 0; i < 2; i++ {
		_, err := a.RecoverDetailed(context.Background())
		if err == nil {
			t.Fatal("RecoverDetailed() expected unresolved error")
		}
		if !strings.Contains(err.Error(), "doctor") || !strings.Contains(err.Error(), "recover") {
			t.Errorf("unresolved recovery error = %q, want doctor/recover guidance", err)
		}
	}
	after := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("repeated unresolved recovery mutated evidence:\nbefore=%#v\nafter=%#v", before, after)
	}
	if f.process.stopCalls != 0 || f.process.launchCalls != 0 {
		t.Errorf("unresolved recovery was destructive: stop=%d launch=%d", f.process.stopCalls, f.process.launchCalls)
	}
}
