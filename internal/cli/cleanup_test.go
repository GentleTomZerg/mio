package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/GentleTomZerg/mio/internal/app"
	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
)

func writeRuntimePending(t *testing.T, stateDir string, pending state.Pending) {
	t.Helper()
	if pending.Version == 0 {
		pending.Version = state.Version
	}
	if err := state.SavePending(stateDir, pending); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverCommandRemovedAndHelpDoesNotMentionIt(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	help := f.run(t, "--help")
	if help.code != 0 {
		t.Fatalf("help exit = %d; stderr=%q", help.code, help.stderr)
	}
	if strings.Contains(help.stdout, "recover") {
		t.Errorf("help still mentions recover:\n%s", help.stdout)
	}
	res := f.run(t, "recover")
	if res.code != 2 {
		t.Fatalf("recover exit = %d, want 2; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stderr, `unknown command "recover"`) {
		t.Errorf("recover stderr = %q", res.stderr)
	}
}

// replaceMihomoWithCompiledStub replaces the fixture's shell-script stub with
// a real compiled executable so process discovery can verify OS executable
// identity exactly as it does for a real mihomo binary.
func replaceMihomoWithCompiledStub(t *testing.T, f *runtimeFixture) {
	t.Helper()
	helperDir := filepath.Join(f.root, "helper")
	if err := os.MkdirAll(helperDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helperDir, "go.mod"), []byte("module helper\n\ngo 1.20\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	helperSource := `package main

import (
	"os"
	"time"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "-t" {
		return
	}
	for {
		time.Sleep(time.Hour)
	}
}
`
	if err := os.WriteFile(filepath.Join(helperDir, "main.go"), []byte(helperSource), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.binary); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", f.binary, ".")
	build.Dir = helperDir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build process helper: %v\n%s", err, out)
	}
}

func TestDoctorAndStopDiscoverUnrecordedOwnedProcessFromGenerationPath(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	generation, runtimePath, err := state.AllocateGeneration(f.stateDir, []byte("work: runtime\n"))
	if err != nil {
		t.Fatal(err)
	}
	upstreamHome := filepath.Join(f.home, ".config", "mihomo")
	replaceMihomoWithCompiledStub(t, f)
	cmd := exec.Command(f.binary, "-d", upstreamHome, "-f", runtimePath)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})

	check := app.DoctorCheck{}
	report := app.DoctorReport{}
	deadline := time.Now().Add(2 * time.Second)
	for {
		doctor := f.run(t, "doctor", "--json")
		if doctor.code == 0 {
			if err := json.Unmarshal([]byte(doctor.stdout), &report); err != nil {
				t.Fatal(err)
			}
			check = doctorCheckByName(t, report, "interrupted")
			if check.Status == "warning" && strings.Contains(check.Detail, "live owned process") {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("doctor failed to discover unrecorded process pid %d: checks=%#v", pid, check)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(check.Detail, "generation "+generation) || !strings.Contains(check.Guidance, "mio stop") {
		t.Errorf("doctor interrupted check = %#v, want discovered process warning with stop guidance", check)
	}

	start := f.run(t, "start")
	if start.code != 1 {
		t.Fatalf("start with unaccounted process exit = %d, want 1; stdout=%q stderr=%q", start.code, start.stdout, start.stderr)
	}
	if !strings.Contains(start.stderr, "process conflict") || !strings.Contains(start.stderr, "mio doctor") || !strings.Contains(start.stderr, "mio stop") {
		t.Errorf("start stderr = %q, want unaccounted process refusal", start.stderr)
	}
	if _, err := platform.Inspect(pid); err != nil {
		t.Fatalf("start disturbed unrecorded owned process: %v", err)
	}

	stop := f.run(t, "stop")
	if stop.code != 0 {
		t.Fatalf("stop exit = %d; stdout=%q stderr=%q", stop.code, stop.stdout, stop.stderr)
	}
	if _, err := platform.Inspect(pid); err == nil || !errors.Is(err, platform.ErrProcessNotFound) {
		t.Fatalf("stop left discovered process pid %d alive: %v", pid, err)
	}
	if _, err := os.Stat(filepath.Dir(runtimePath)); !os.IsNotExist(err) {
		t.Errorf("stop retained unreferenced generation %s: %v", generation, err)
	}
	doctorAfter := f.run(t, "doctor", "--json")
	if doctorAfter.code != 0 {
		t.Fatalf("doctor after stop exit = %d; stdout=%q stderr=%q", doctorAfter.code, doctorAfter.stdout, doctorAfter.stderr)
	}
	var afterReport app.DoctorReport
	if err := json.Unmarshal([]byte(doctorAfter.stdout), &afterReport); err != nil {
		t.Fatal(err)
	}
	if check := doctorCheckByName(t, afterReport, "interrupted"); check.Status != "pass" {
		t.Errorf("doctor after stop interrupted check = %#v, want pass", check)
	}
}

func TestInterruptedEvidenceBlocksMutationsUntilStopCleansIt(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	f.writeState(t, state.Record{
		Version:          state.Version,
		SelectedProvider: "work",
		Deployment:       &state.Deployment{Provider: "work", Generation: "0000001"},
	})
	writeRuntimePending(t, f.stateDir, state.Pending{
		Operation:         "switch",
		Phase:             "launching",
		Previous:          "0000001",
		PreviousProvider:  "work",
		PreviousSelection: "work",
		Candidate:         "0000002",
		CandidateProvider: "travel",
		IntendedSelection: "travel",
	})
	before, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{{"start"}, {"restart"}, {"provider", "switch", "travel"}} {
		res := f.run(t, args...)
		if res.code != 1 {
			t.Fatalf("%v exit = %d, want 1; stdout=%q stderr=%q", args, res.code, res.stdout, res.stderr)
		}
		for _, want := range []string{"interrupted switch operation", "phase launching", "mio doctor", "mio stop"} {
			if !strings.Contains(res.stderr, want) {
				t.Errorf("%v stderr = %q, want %q", args, res.stderr, want)
			}
		}
	}
	after, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if after.SelectedProvider != before.SelectedProvider || after.Deployment == nil || after.Deployment.Generation != before.Deployment.Generation {
		t.Errorf("refused mutation changed state: before=%#v after=%#v", before, after)
	}
	if _, exists, err := state.LoadPending(f.stateDir); err != nil || !exists {
		t.Errorf("refused mutation changed pending evidence: exists=%v err=%v", exists, err)
	}
	if _, err := os.Stat(f.pidFile); !os.IsNotExist(err) {
		t.Errorf("refused mutation launched process: %v", err)
	}

	stop := f.run(t, "stop")
	if stop.code != 0 {
		t.Fatalf("stop exit = %d; stdout=%q stderr=%q", stop.code, stop.stdout, stop.stderr)
	}
	if _, exists, err := state.LoadPending(f.stateDir); err != nil || exists {
		t.Errorf("pending after stop exists=%v err=%v, want cleared", exists, err)
	}
	start := f.run(t, "start")
	if start.code != 0 {
		t.Fatalf("start after stop exit = %d; stdout=%q stderr=%q", start.code, start.stdout, start.stderr)
	}
}

func TestStopCleansLegacyPendingEvidenceAndKeepsStoppedDeploymentState(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	if start := f.run(t, "start"); start.code != 0 {
		t.Fatalf("start exit = %d; stderr=%q", start.code, start.stderr)
	}
	pid := f.waitForPIDFile(t)
	// Simulate an older pending file with fields this version no longer has.
	legacy := `{
  "version": 1,
  "operation": "switch",
  "phase": "activating",
  "was_running": true,
  "previous": "0000001",
  "previous_provider": "work",
  "previous_selection": "work",
  "previous_dns_owned": false,
  "candidate": "0000002",
  "candidate_provider": "travel",
  "intended_selection": "travel"
}
`
	if err := os.WriteFile(filepath.Join(f.stateDir, "pending.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	doctor := f.run(t, "doctor", "--json")
	if doctor.code != 0 {
		t.Fatalf("doctor exit = %d, want 0 warning; stdout=%q stderr=%q", doctor.code, doctor.stdout, doctor.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(doctor.stdout), &report); err != nil {
		t.Fatal(err)
	}
	if check := doctorCheckByName(t, report, "interrupted"); check.Status != "warning" || !strings.Contains(check.Detail, "interrupted switch operation") {
		t.Errorf("interrupted check = %#v, want legacy pending warning", check)
	}

	stop := f.run(t, "stop")
	if stop.code != 0 {
		t.Fatalf("stop exit = %d; stdout=%q stderr=%q", stop.code, stop.stdout, stop.stderr)
	}
	if _, err := platform.Inspect(pid); err == nil || !errors.Is(err, platform.ErrProcessNotFound) {
		t.Fatalf("stop left owned process %d alive: %v", pid, err)
	}
	record, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "work" || record.Deployment == nil || record.Deployment.Provider != "work" || record.Deployment.Generation != "0000001" || record.Instance != nil {
		t.Errorf("state after stop = %#v, want stopped work deployment retained", record)
	}
	if _, exists, err := state.LoadPending(f.stateDir); err != nil || exists {
		t.Errorf("pending exists=%v err=%v after stop, want cleared", exists, err)
	}
}

func TestStatusReportsInterruptedFields(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	f.writeState(t, state.Record{Version: state.Version, SelectedProvider: "work"})
	writeRuntimePending(t, f.stateDir, state.Pending{Operation: "start", Phase: "launching", Candidate: "0000001", CandidateProvider: "work"})
	res := f.run(t, "status", "--json")
	if res.code != 1 {
		t.Fatalf("status exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	var status app.Status
	if err := json.Unmarshal([]byte(res.stdout), &status); err != nil {
		t.Fatal(err)
	}
	if !status.Interrupted || len(status.InterruptedReasons) != 1 || !strings.Contains(status.InterruptedReasons[0], "interrupted start operation") {
		t.Errorf("status interrupted fields = %v %#v", status.Interrupted, status.InterruptedReasons)
	}
	if strings.Contains(res.stdout, "recovery") {
		t.Errorf("status JSON still mentions recovery: %s", res.stdout)
	}
	human := f.run(t, "status")
	if human.code != 1 {
		t.Fatalf("human status exit = %d, want 1", human.code)
	}
	for _, want := range []string{"Interrupted: yes", "interrupted start operation"} {
		if !strings.Contains(human.stdout, want) {
			t.Errorf("human status = %q, want %q", human.stdout, want)
		}
	}
	if strings.Contains(human.stdout, "Recovery") || strings.Contains(human.stdout, "recovery") {
		t.Errorf("human status mentions recovery: %q", human.stdout)
	}
}
