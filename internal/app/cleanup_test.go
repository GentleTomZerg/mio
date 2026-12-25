package app

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
)

func TestStopCleanSlateKeepsSelectionDeploymentAndHistory(t *testing.T) {
	f := newSwitchFixture(t)
	previous := allocateDummyGeneration(t, f)
	committed := allocateDummyGeneration(t, f)
	candidate := allocateDummyGeneration(t, f)
	_ = previous
	record := state.Record{
		Version:            state.Version,
		SelectedProvider:   "work",
		Deployment:         &state.Deployment{Provider: "work", Generation: committed},
		PreviousGeneration: previous,
		Instance: &state.Instance{
			PID:        40000,
			StartToken: "old",
			Executable: "/stub/mihomo",
			Arguments:  []string{"-f", "runtime.yaml"},
			UID:        os.Getuid(),
		},
	}
	saveRecord(t, f, record)
	writePending(t, f, state.Pending{Operation: "switch", Phase: "launching", Candidate: candidate, CandidateProvider: "travel"})
	stopped := false
	f.process.checkHook = func(inst mihomo.Instance) (platform.ProcessIdentity, error) {
		if stopped {
			return platform.ProcessIdentity{}, mihomo.ErrProcessExited
		}
		return platform.ProcessIdentity{PID: inst.PID, StartedAt: inst.StartedAt, StartToken: inst.StartToken, Executable: inst.Executable, Arguments: inst.Arguments, UID: inst.UID}, nil
	}
	f.process.stopHook = func(context.Context, mihomo.Instance) error {
		stopped = true
		return nil
	}

	result, err := f.app().StopDetailed(context.Background())
	if err != nil {
		t.Fatalf("StopDetailed() error = %v", err)
	}
	if result.AlreadyStopped || result.Provider != "work" || result.Generation != committed {
		t.Errorf("StopDetailed() result = %#v", result)
	}
	loaded, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.SelectedProvider != "work" || loaded.Deployment == nil || loaded.Deployment.Provider != "work" || loaded.Deployment.Generation != committed || loaded.PreviousGeneration != previous || loaded.Instance != nil {
		t.Errorf("state after stop = %#v", loaded)
	}
	if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || exists {
		t.Errorf("pending exists=%v err=%v, want cleared", exists, err)
	}
	expected := map[string]bool{previous: true, committed: true}
	for _, generation := range generationNames(t, f) {
		if !expected[generation] {
			t.Errorf("generation %s retained after stop, want only %v", generation, expected)
		}
	}

	again, err := f.app().StopDetailed(context.Background())
	if err != nil {
		t.Fatalf("second StopDetailed() error = %v", err)
	}
	if !again.AlreadyStopped || result.Provider != again.Provider || result.Generation != again.Generation {
		t.Errorf("second StopDetailed() result = %#v", again)
	}
	if f.process.stopCalls != 1 {
		t.Errorf("stop calls after clean retry = %d, want 1", f.process.stopCalls)
	}
}

func TestStopPartialCleanupCleansVerifiedArtifactsAndPreservesAmbiguity(t *testing.T) {
	original := platform.AutomaticDNS()
	applied := platform.ExplicitDNS("198.18.0.2")
	dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": applied})
	f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
	oldGen := allocateDummyGeneration(t, f)
	candidateGen := allocateDummyGeneration(t, f)
	recordInstance := &state.Instance{
		PID:        40000,
		StartToken: "changed-pid-identity",
		Executable: "/stub/mihomo",
		Arguments:  []string{"-f", "old-runtime.yaml"},
		UID:        os.Getuid(),
	}
	record := state.Record{
		Version:          state.Version,
		SelectedProvider: "work",
		Deployment:       &state.Deployment{Provider: "work", Generation: oldGen},
		Instance:         recordInstance,
	}
	saveRecord(t, f, record)
	candidate := mihomo.Instance{
		PID:        41001,
		StartedAt:  f.now,
		StartToken: "candidate-token",
		Executable: "/stub/mihomo",
		Arguments:  []string{"-d", f.upstream, "-f", "candidate-runtime.yaml"},
		UID:        os.Getuid(),
	}
	writePending(t, f, state.Pending{
		Operation:         "switch",
		Phase:             "activating",
		Previous:          oldGen,
		PreviousProvider:  "work",
		Candidate:         candidateGen,
		CandidateProvider: "travel",
		Instance:          instanceToState(candidate),
	})
	if err := state.SaveDNS(f.paths.StateDir, state.DNSRecord{
		Version:  state.Version,
		Service:  "Wi-Fi",
		Original: stateDNSValue(original),
		Applied:  stateDNSValue(applied),
	}); err != nil {
		t.Fatal(err)
	}
	candidateStopped := false
	recordedGone := false
	f.process.checkHook = func(inst mihomo.Instance) (platform.ProcessIdentity, error) {
		switch inst.PID {
		case recordInstance.PID:
			if recordedGone {
				return platform.ProcessIdentity{}, mihomo.ErrProcessExited
			}
			return platform.ProcessIdentity{}, mihomo.ErrIdentityMismatch
		case candidate.PID:
			if candidateStopped {
				return platform.ProcessIdentity{}, mihomo.ErrProcessExited
			}
			return platform.ProcessIdentity{PID: inst.PID, StartedAt: inst.StartedAt, StartToken: inst.StartToken, Executable: inst.Executable, Arguments: inst.Arguments, UID: inst.UID}, nil
		default:
			return platform.ProcessIdentity{}, mihomo.ErrProcessExited
		}
	}
	f.process.stopHook = func(_ context.Context, inst mihomo.Instance) error {
		if inst.PID != candidate.PID {
			return errors.New("unexpected stop of ambiguous or unrelated process")
		}
		candidateStopped = true
		return nil
	}

	first, err := f.app().StopDetailed(context.Background())
	if err == nil {
		t.Fatal("StopDetailed() expected partial cleanup error while ambiguous PID remains")
	}
	requireContains(t, err.Error(), "stop incomplete", "ambiguous", "foreign process left untouched", "unresolved evidence retained", "mio doctor")
	if len(dns.writes) != 1 || !dns.values["Wi-Fi"].Equal(original) {
		t.Errorf("DNS not restored despite ambiguity: writes=%#v value=%v", dns.writes, dns.values["Wi-Fi"])
	}
	if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
		t.Errorf("dns.json exists=%v err=%v after restore, want cleared", exists, err)
	}
	if !candidateStopped || f.process.stopCalls != 1 {
		t.Errorf("verified candidate stop calls=%d stopped=%v, want 1/true", f.process.stopCalls, candidateStopped)
	}
	loaded, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded.Instance, recordInstance) {
		t.Errorf("ambiguous record instance = %#v, want preserved %#v", loaded.Instance, recordInstance)
	}
	if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || exists {
		t.Errorf("pending exists=%v err=%v, want cleared once candidate evidence is proven clean", exists, err)
	}
	if first.AlreadyStopped {
		t.Errorf("StopDetailed() result = %#v, want stopped candidate reported", first)
	}
	if readRuntimeExists(t, f, candidateGen) {
		t.Errorf("proven-clean candidate generation %s retained after partial stop", candidateGen)
	}
	if !readRuntimeExists(t, f, oldGen) {
		t.Errorf("committed generation %s removed after partial stop", oldGen)
	}

	// Retrying while the ambiguity is unresolved is idempotent and signals
	// nothing twice.
	if _, err := f.app().StopDetailed(context.Background()); err == nil {
		t.Fatal("retry with unresolved ambiguity expected error")
	}
	if f.process.stopCalls != 1 || len(dns.writes) != 1 {
		t.Errorf("unresolved retry repeated actions: stop=%d dnsWrites=%d", f.process.stopCalls, len(dns.writes))
	}

	// Once the ambiguous ownership is resolved, retrying stop clears the
	// remaining evidence and finishes cleanup.
	recordedGone = true
	if _, err := f.app().StopDetailed(context.Background()); err != nil {
		t.Fatalf("StopDetailed() after ambiguity resolved error = %v", err)
	}
	loaded, err = state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Instance != nil {
		t.Errorf("instance after resolved stop = %#v, want cleared", loaded.Instance)
	}
	if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || exists {
		t.Errorf("pending after resolved stop exists=%v err=%v, want cleared", exists, err)
	}
	if readRuntimeExists(t, f, candidateGen) {
		t.Errorf("candidate generation retained after resolved stop")
	}
	if !readRuntimeExists(t, f, oldGen) {
		t.Errorf("committed generation removed after resolved stop")
	}
	if f.process.stopCalls != 1 || len(dns.writes) != 1 {
		t.Errorf("resolved retry repeated actions: stop=%d dnsWrites=%d", f.process.stopCalls, len(dns.writes))
	}
}

func TestDoctorInterruptedReportsDiscoveredLiveProcessButNotCommittedRecordedInstance(t *testing.T) {
	f := newSwitchFixture(t)
	record, inst := saveRunningWork(t, f)
	saveRecord(t, f, record)
	f.process.checkHook = func(got mihomo.Instance) (platform.ProcessIdentity, error) {
		if got.PID == inst.PID && got.StartToken == inst.StartToken {
			return platform.ProcessIdentity{PID: inst.PID, StartedAt: inst.StartedAt, StartToken: inst.StartToken, Executable: inst.Executable, Arguments: inst.Arguments, UID: inst.UID}, nil
		}
		return platform.ProcessIdentity{}, mihomo.ErrProcessExited
	}
	// The recorded committed instance is expected and must not be reported as
	// an interrupted leftover.
	report := f.app().Doctor(context.Background())
	check := appDoctorCheckByName(t, report, DoctorInterrupted)
	if check.Status != "pass" {
		t.Errorf("interrupted check with only recorded committed instance = %#v, want pass", check)
	}

	// A second live owned process for another generation path is discovered.
	f.process.locateHook = func(_ context.Context, runtimePath string) ([]mihomo.Instance, error) {
		if strings.Contains(runtimePath, "0000001") {
			return nil, nil
		}
		return []mihomo.Instance{{
			PID:        41099,
			StartedAt:  f.now,
			StartToken: "orphan-token",
			Executable: "/stub/mihomo",
			Arguments:  []string{"-f", runtimePath},
			UID:        os.Getuid(),
		}}, nil
	}
	orphanGen := allocateDummyGeneration(t, f)
	f.process.checkHook = func(got mihomo.Instance) (platform.ProcessIdentity, error) {
		if got.PID == inst.PID && got.StartToken == inst.StartToken {
			return platform.ProcessIdentity{PID: inst.PID, StartedAt: inst.StartedAt, StartToken: inst.StartToken, Executable: inst.Executable, Arguments: inst.Arguments, UID: inst.UID}, nil
		}
		if got.PID == 41099 {
			return platform.ProcessIdentity{PID: got.PID, StartedAt: got.StartedAt, StartToken: got.StartToken, Executable: got.Executable, Arguments: got.Arguments, UID: got.UID}, nil
		}
		return platform.ProcessIdentity{}, mihomo.ErrProcessExited
	}
	report = f.app().Doctor(context.Background())
	check = appDoctorCheckByName(t, report, DoctorInterrupted)
	if check.Status != "warning" || !strings.Contains(check.Detail, "live owned process pid 41099") || !strings.Contains(check.Detail, "generation "+orphanGen) {
		t.Errorf("interrupted check = %#v, want discovered orphan warning", check)
	}
}

func TestStopPartialCleanupPreservesAmbiguousPendingEvidence(t *testing.T) {
	original := platform.AutomaticDNS()
	applied := platform.ExplicitDNS("198.18.0.2")
	dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": applied})
	f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
	candidateGen := allocateDummyGeneration(t, f)
	pendingInstance := mihomo.Instance{
		PID:        42000,
		StartedAt:  f.now,
		StartToken: "pending-token",
		Executable: "/stub/mihomo",
		Arguments:  []string{"-f", "runtime.yaml"},
		UID:        os.Getuid(),
	}
	writePending(t, f, state.Pending{
		Operation:         "switch",
		Phase:             "activating",
		Previous:          "0000000",
		PreviousProvider:  "work",
		Candidate:         candidateGen,
		CandidateProvider: "travel",
		IntendedSelection: "travel",
		Instance:          instanceToState(pendingInstance),
	})
	if err := state.SaveDNS(f.paths.StateDir, state.DNSRecord{
		Version:  state.Version,
		Service:  "Wi-Fi",
		Original: stateDNSValue(original),
		Applied:  stateDNSValue(applied),
	}); err != nil {
		t.Fatal(err)
	}
	pendingGone := false
	f.process.checkHook = func(inst mihomo.Instance) (platform.ProcessIdentity, error) {
		if pendingGone {
			return platform.ProcessIdentity{}, mihomo.ErrProcessExited
		}
		return platform.ProcessIdentity{}, mihomo.ErrIdentityMismatch
	}

	_, err := f.app().StopDetailed(context.Background())
	if err == nil {
		t.Fatal("StopDetailed() expected error while pending process is ambiguous")
	}
	requireContains(t, err.Error(), "stop incomplete", "ambiguous", "foreign process left untouched", "unresolved evidence retained")
	assertDNSValue(t, dns.values["Wi-Fi"], original)
	if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
		t.Errorf("dns.json exists=%v err=%v after partial stop, want cleared", exists, err)
	}
	loadedPending, exists, err := state.LoadPending(f.paths.StateDir)
	if err != nil || !exists {
		t.Fatalf("pending exists=%v err=%v, want ambiguous pending evidence retained", exists, err)
	}
	if loadedPending.Candidate != candidateGen || loadedPending.Instance == nil || loadedPending.Instance.PID != pendingInstance.PID {
		t.Errorf("pending evidence = %#v, want candidate and instance retained", loadedPending)
	}
	if !readRuntimeExists(t, f, candidateGen) {
		t.Errorf("candidate generation %s removed while pending ownership ambiguous", candidateGen)
	}
	if f.process.stopCalls != 0 {
		t.Errorf("stop calls = %d, want ambiguous pending process never signaled", f.process.stopCalls)
	}

	pendingGone = true
	if _, err := f.app().StopDetailed(context.Background()); err != nil {
		t.Fatalf("StopDetailed() after pending ambiguity resolved error = %v", err)
	}
	if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || exists {
		t.Errorf("pending after resolved stop exists=%v err=%v, want cleared", exists, err)
	}
	if readRuntimeExists(t, f, candidateGen) {
		t.Errorf("candidate generation retained after resolved stop")
	}
	if f.process.stopCalls != 0 {
		t.Errorf("resolved stop calls = %d, want ambiguous pending process never signaled", f.process.stopCalls)
	}
}
