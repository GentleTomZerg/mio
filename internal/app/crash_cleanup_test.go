package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GentleTomZerg/mio/internal/config"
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

type crashWrite struct {
	kind  string
	count int
	after bool
}

func runCrashWrites(t *testing.T, setup func() (*appFixture, *liveTracker), op func(*App) error, counts map[string]int) int {
	t.Helper()
	f, _ := setup()
	a := f.app()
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
	_ = op(a)
	total := 0
	for _, count := range counts {
		total += count
	}
	return total
}

func runCrashInjected(t *testing.T, setup func() (*appFixture, *liveTracker), op func(*App) error, site crashWrite) (*appFixture, *liveTracker, bool) {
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
			if recovered := recover(); recovered != nil {
				if _, ok := recovered.(crashPanic); !ok {
					panic(recovered)
				}
				crashed = true
			}
		}()
		_ = op(a)
	}()
	return f, tracker, crashed
}

func restoreLiveGenerationDirs(t *testing.T, f *appFixture, tracker *liveTracker) {
	t.Helper()
	// A recovered test panic runs defers, whereas a real process crash does not.
	// Restore the generation directories that a real crash would leave behind so
	// runtime-path discovery sees the same durable layout.
	for _, inst := range tracker.live {
		runtimePath := ""
		for i := 0; i+1 < len(inst.Arguments); i++ {
			if inst.Arguments[i] == "-f" {
				runtimePath = inst.Arguments[i+1]
				break
			}
		}
		if runtimePath == "" {
			continue
		}
		if _, err := os.Stat(runtimePath); err == nil {
			continue
		}
		dir := filepath.Dir(runtimePath)
		if !strings.HasPrefix(runtimePath, filepath.Join(f.paths.StateDir, "generations")) {
			continue
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(runtimePath, []byte("work: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func verifyCrashCleanupWithStop(t *testing.T, setup func() (*appFixture, *liveTracker), op func(*App) error, label string, assertClean func(*appFixture)) {
	t.Helper()
	counts := make(map[string]int)
	runCrashWrites(t, setup, op, counts)
	for kind, total := range counts {
		for count := 1; count <= total; count++ {
			for _, after := range []bool{false, true} {
				f, tracker, crashed := runCrashInjected(t, setup, op, crashWrite{kind: kind, count: count, after: after})
				if !crashed {
					t.Fatalf("%s: crash %s#%d after=%v did not trigger", label, kind, count, after)
				}
				restoreLiveGenerationDirs(t, f, tracker)
				if len(tracker.live) > 1 {
					t.Fatalf("%s crash %s#%d after=%v left %d live processes, want at most 1", label, kind, count, after, len(tracker.live))
				}
				doctor := f.app().Doctor(context.Background())
				check := appDoctorCheckByName(t, doctor, DoctorInterrupted)
				if check.Status == "fail" {
					t.Errorf("%s crash %s#%d after=%v doctor interrupted failure: %#v", label, kind, count, after, check)
				}
				stopApp := f.app()
				if _, err := stopApp.StopDetailed(context.Background()); err != nil {
					t.Errorf("%s crash %s#%d after=%v stop error = %v", label, kind, count, after, err)
				}
				if len(tracker.live) != 0 {
					t.Errorf("%s crash %s#%d after=%v stop left live processes: %#v", label, kind, count, after, tracker.live)
				}
				if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || exists {
					t.Errorf("%s crash %s#%d after=%v pending exists=%v err=%v", label, kind, count, after, exists, err)
				}
				loaded, err := state.Load(f.paths.StateDir)
				if err != nil {
					t.Errorf("%s crash %s#%d after=%v load state: %v", label, kind, count, after, err)
				}
				if loaded.Instance != nil {
					t.Errorf("%s crash %s#%d after=%v state instance not cleared: %#v", label, kind, count, after, loaded.Instance)
				}
				if assertClean != nil {
					assertClean(f)
				}
				// A clean start after cleanup owns exactly one process, never a duplicate.
				startApp := f.app()
				if _, err := startApp.StartDetailed(context.Background(), StartOptions{}); err != nil {
					t.Errorf("%s crash %s#%d after=%v start after stop error = %v", label, kind, count, after, err)
				} else if len(tracker.live) != 1 {
					t.Errorf("%s crash %s#%d after=%v start left %d live processes, want 1", label, kind, count, after, len(tracker.live))
				}
				if _, err := startApp.StopDetailed(context.Background()); err != nil {
					t.Errorf("%s crash %s#%d after=%v final stop error = %v", label, kind, count, after, err)
				}
				if len(tracker.live) != 0 {
					t.Errorf("%s crash %s#%d after=%v final stop left live processes", label, kind, count, after)
				}
				if assertClean != nil {
					assertClean(f)
				}
			}
		}
	}
}

func TestCrashDuringMutationIsCleanedByDoctorAndStopWithoutDuplicates(t *testing.T) {
	t.Run("running switch", func(t *testing.T) {
		verifyCrashCleanupWithStop(t, func() (*appFixture, *liveTracker) {
			f := newSwitchFixture(t)
			_, oldInst := saveRunningWork(t, f)
			return f, attachLiveTracker(f, oldInst)
		}, func(a *App) error {
			_, err := a.SwitchDetailed(context.Background(), "travel")
			return err
		}, "running switch", nil)
	})

	t.Run("stopped start", func(t *testing.T) {
		verifyCrashCleanupWithStop(t, func() (*appFixture, *liveTracker) {
			f := newSwitchFixture(t)
			saveRecord(t, f, state.Record{Version: state.Version, SelectedProvider: "work"})
			return f, attachLiveTracker(f)
		}, func(a *App) error {
			_, err := a.StartDetailed(context.Background(), StartOptions{})
			return err
		}, "stopped start", nil)
	})

	t.Run("running restart", func(t *testing.T) {
		verifyCrashCleanupWithStop(t, func() (*appFixture, *liveTracker) {
			f := newSwitchFixture(t)
			_, oldInst := saveRunningWork(t, f)
			return f, attachLiveTracker(f, oldInst)
		}, func(a *App) error {
			_, err := a.RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
			return err
		}, "running restart", nil)
	})

	t.Run("stopped switch", func(t *testing.T) {
		verifyCrashCleanupWithStop(t, func() (*appFixture, *liveTracker) {
			f := newSwitchFixture(t)
			saveRecord(t, f, state.Record{Version: state.Version, SelectedProvider: "work"})
			return f, attachLiveTracker(f)
		}, func(a *App) error {
			_, err := a.SwitchDetailed(context.Background(), "travel")
			return err
		}, "stopped switch", nil)
	})
}

func TestCrashDuringStopIsCleanedByRetry(t *testing.T) {
	setup := func() (*appFixture, *liveTracker) {
		f := newSwitchFixture(t)
		_, oldInst := saveRunningWork(t, f)
		return f, attachLiveTracker(f, oldInst)
	}
	op := func(a *App) error {
		_, err := a.StopDetailed(context.Background())
		return err
	}
	counts := make(map[string]int)
	runCrashWrites(t, setup, op, counts)
	for kind, total := range counts {
		for count := 1; count <= total; count++ {
			for _, after := range []bool{false, true} {
				f, tracker, crashed := runCrashInjected(t, setup, op, crashWrite{kind: kind, count: count, after: after})
				if !crashed {
					t.Fatalf("stop crash %s#%d after=%v did not trigger", kind, count, after)
				}
				if len(tracker.live) > 1 {
					t.Fatalf("stop crash %s#%d after=%v left %d live", kind, count, after, len(tracker.live))
				}
				if _, err := f.app().StopDetailed(context.Background()); err != nil {
					t.Errorf("stop retry after crash %s#%d after=%v error = %v", kind, count, after, err)
				}
				if len(tracker.live) != 0 {
					t.Errorf("stop retry after crash %s#%d after=%v left live processes: %#v", kind, count, after, tracker.live)
				}
				if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || exists {
					t.Errorf("stop retry after crash %s#%d after=%v pending exists=%v err=%v", kind, count, after, exists, err)
				}
				loaded, err := state.Load(f.paths.StateDir)
				if err != nil || loaded.Instance != nil {
					t.Errorf("stop retry after crash %s#%d after=%v state=%#v err=%v", kind, count, after, loaded, err)
				}
			}
		}
	}
}

func TestCrashDuringManagedDNSStartRestoresDNSOnStop(t *testing.T) {
	original := platform.AutomaticDNS()
	var dns *fakeDNS
	setup := func() (*appFixture, *liveTracker) {
		dns = newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": original})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		return f, attachLiveTracker(f)
	}
	op := func(a *App) error {
		_, err := a.StartDetailed(context.Background(), StartOptions{})
		return err
	}
	counts := make(map[string]int)
	runCrashWrites(t, setup, op, counts)
	if counts["dns"] == 0 {
		t.Fatal("managed DNS start wrote no DNS record; test setup is wrong")
	}
	for kind, total := range counts {
		for count := 1; count <= total; count++ {
			for _, after := range []bool{false, true} {
				f, tracker, crashed := runCrashInjected(t, setup, op, crashWrite{kind: kind, count: count, after: after})
				if !crashed {
					t.Fatalf("DNS crash %s#%d after=%v did not trigger", kind, count, after)
				}
				restoreLiveGenerationDirs(t, f, tracker)
				if len(tracker.live) > 1 {
					t.Fatalf("DNS crash %s#%d after=%v left %d live", kind, count, after, len(tracker.live))
				}
				if _, err := f.app().StopDetailed(context.Background()); err != nil {
					t.Errorf("DNS stop after crash %s#%d after=%v error = %v", kind, count, after, err)
				}
				if len(tracker.live) != 0 {
					t.Errorf("DNS stop after crash %s#%d after=%v left live processes", kind, count, after)
				}
				assertDNSValue(t, dns.values["Wi-Fi"], original)
				if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
					t.Errorf("DNS evidence after stop crash %s#%d after=%v exists=%v err=%v", kind, count, after, exists, err)
				}
				if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || exists {
					t.Errorf("pending after DNS stop crash %s#%d after=%v exists=%v err=%v", kind, count, after, exists, err)
				}
			}
		}
	}
}

func TestCrashDuringManagedDNSReplacementsAndStopRestoreDNS(t *testing.T) {
	original := platform.AutomaticDNS()
	applied := platform.ExplicitDNS("198.18.0.2")
	var dns *fakeDNS

	setupRunning := func(applyBefore bool) func() (*appFixture, *liveTracker) {
		return func() (*appFixture, *liveTracker) {
			f := newSwitchFixture(t)
			dns = newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": original})
			if applyBefore {
				dns.values["Wi-Fi"] = applied
			}
			f.dns = dns
			f.prefs.DNS = config.DNSPreferences{Manage: true, NetworkService: "auto", Server: "198.18.0.2"}
			_, oldInst := saveRunningWork(t, f)
			if applyBefore {
				if err := state.SaveDNS(f.paths.StateDir, state.DNSRecord{
					Version:  state.Version,
					Service:  "Wi-Fi",
					Original: stateDNSValue(original),
					Applied:  stateDNSValue(applied),
				}); err != nil {
					t.Fatal(err)
				}
			}
			return f, attachLiveTracker(f, oldInst)
		}
	}
	assertDNSRestored := func(f *appFixture) {
		t.Helper()
		assertDNSValue(t, dns.values["Wi-Fi"], original)
		if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
			t.Errorf("dns.json exists=%v err=%v after cleanup, want cleared", exists, err)
		}
	}

	verifyCrashCleanupWithStop(t, setupRunning(false), func(a *App) error {
		_, err := a.SwitchDetailed(context.Background(), "travel")
		return err
	}, "managed DNS switch", assertDNSRestored)
	verifyCrashCleanupWithStop(t, setupRunning(false), func(a *App) error {
		_, err := a.RestartDetailed(context.Background(), StartOptions{Provider: "travel"})
		return err
	}, "managed DNS restart", assertDNSRestored)
	verifyCrashCleanupWithStop(t, setupRunning(true), func(a *App) error {
		_, err := a.StopDetailed(context.Background())
		return err
	}, "managed DNS stop", assertDNSRestored)
}
