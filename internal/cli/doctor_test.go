package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/GentleTomZerg/mio/internal/app"
	"github.com/GentleTomZerg/mio/internal/state"
)

func doctorCheckByName(t *testing.T, report app.DoctorReport, name string) app.DoctorCheck {
	t.Helper()
	for _, check := range report.Checks {
		if check.Name == name {
			return check
		}
	}
	t.Fatalf("doctor report missing check %q: %#v", name, report.Checks)
	return app.DoctorCheck{}
}

func writeDoctorBinary(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorFreshMachineJSONAndNoSideEffects(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeDoctorBinary(t, filepath.Join(binDir, "mihomo"))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	before := captureTree(t, root)
	res := runCLI(t, []string{"doctor", "--json"}, nil, home, root, "test")
	if res.code != 0 {
		t.Fatalf("fresh doctor exit = %d, want 0; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(res.stdout), &report); err != nil {
		t.Fatalf("unmarshal doctor JSON: %v\n%s", err, res.stdout)
	}
	wantNames := []string{"binary", "paths", "permissions", "policy", "cache", "conflicts", "interrupted", "dns", "tun"}
	gotNames := make([]string, 0, len(report.Checks))
	for _, check := range report.Checks {
		gotNames = append(gotNames, check.Name)
	}
	if !reflect.DeepEqual(gotNames, wantNames) {
		t.Errorf("check identifiers = %v, want %v", gotNames, wantNames)
	}
	if check := doctorCheckByName(t, report, "paths"); check.Status != "warning" || !strings.Contains(check.Guidance, "mio init") {
		t.Errorf("fresh paths check = %#v, want warning with mio init guidance", check)
	}
	if check := doctorCheckByName(t, report, "policy"); check.Status != "warning" || !strings.Contains(check.Detail, "not initialized") {
		t.Errorf("fresh policy check = %#v, want uninitialized warning", check)
	}
	if check := doctorCheckByName(t, report, "interrupted"); check.Status != "pass" {
		t.Errorf("fresh interrupted check = %#v, want pass", check)
	}
	if strings.Contains(res.stdout, "SECRET") || strings.Contains(res.stderr, "SECRET") {
		t.Errorf("fresh doctor leaked secret text: stdout=%q stderr=%q", res.stdout, res.stderr)
	}
	if after := captureTree(t, root); !reflect.DeepEqual(before, after) {
		t.Errorf("fresh doctor mutated files:\nbefore=%#v\nafter=%#v", before, after)
	}

	human := runCLI(t, []string{"doctor"}, nil, home, root, "test")
	if human.code != 0 {
		t.Fatalf("fresh human doctor exit = %d; stderr=%q", human.code, human.stderr)
	}
	for _, want := range []string{"Checks:", "binary: pass", "paths: warning", "Guidance:", "mio init"} {
		if !strings.Contains(human.stdout, want) {
			t.Errorf("human doctor stdout = %q, want %q", human.stdout, want)
		}
	}
}

func TestDoctorPermissionsCheckReportsAndMutatesNothing(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	configDir := f.configDir
	if err := os.Chmod(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(configDir, 0o700) })
	providersPath := filepath.Join(configDir, "providers.yaml")
	if err := os.Chmod(providersPath, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(providersPath, 0o600) })

	before := captureTree(t, f.configDir, f.stateDir)
	res := f.run(t, "doctor", "--json")
	if res.code != 1 {
		t.Fatalf("doctor exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(res.stdout), &report); err != nil {
		t.Fatalf("unmarshal doctor JSON: %v\n%s", err, res.stdout)
	}
	check := doctorCheckByName(t, report, "permissions")
	if check.Status != "fail" {
		t.Errorf("permissions check = %#v, want fail", check)
	}
	for _, want := range []string{"0755", "0644", "want 0700", "want 0600"} {
		if !strings.Contains(check.Detail, want) {
			t.Errorf("permissions detail = %q, want %q", check.Detail, want)
		}
	}
	if !strings.Contains(check.Guidance, "chmod") || !strings.Contains(check.Guidance, "mio doctor") {
		t.Errorf("permissions guidance = %q", check.Guidance)
	}
	if !report.HasFailure() {
		t.Errorf("report HasFailure() = false, want true")
	}
	if after := captureTree(t, f.configDir, f.stateDir); !reflect.DeepEqual(before, after) {
		t.Errorf("doctor mutated files:\nbefore=%#v\nafter=%#v", before, after)
	}
}

func TestDoctorConflictsProcessIdentityAndRuntime(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	configDir := filepath.Join(root, "config")
	stateDir := filepath.Join(root, "state")
	cwd := filepath.Join(root, "cwd")
	for _, dir := range []string{home, configDir, stateDir, cwd} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	binary := filepath.Join(root, "mihomo")
	writeDoctorBinary(t, binary)
	providers := "proxy-providers:\n  work:\n    type: file\n    path: ./proxy_providers/work.yaml\n"
	mioPreferences := "mihomo:\n  binary: " + binary + "\n  home: " + filepath.Join(home, ".config", "mihomo") + "\ndns:\n  manage: false\n"
	f := newConfigFixture(t, configBaseFixture, providers, mioPreferences, configCacheFixture)
	record := state.Record{
		Version:          state.Version,
		SelectedProvider: "work",
		Deployment:       &state.Deployment{Provider: "work", Generation: "0000099"},
		Instance: &state.Instance{
			PID:        os.Getpid(),
			StartedAt:  time.Now().UTC(),
			StartToken: "not-the-real-launch-token",
			Executable: "/stub/mihomo",
			Arguments:  []string{"-f", "runtime.yaml"},
			UID:        os.Getuid(),
		},
	}
	if err := state.Save(f.stateDir, record); err != nil {
		t.Fatal(err)
	}

	before := captureTree(t, f.configDir, f.stateDir)
	res := f.run(t, "doctor", "--json")
	if res.code != 1 {
		t.Fatalf("doctor exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(res.stdout), &report); err != nil {
		t.Fatal(err)
	}
	check := doctorCheckByName(t, report, "conflicts")
	if check.Status != "fail" {
		t.Errorf("conflicts check = %#v, want fail", check)
	}
	for _, want := range []string{"does not match owned identity", "foreign process left untouched", "generation 0000099 runtime is unavailable"} {
		if !strings.Contains(check.Detail, want) {
			t.Errorf("conflicts detail = %q, want %q", check.Detail, want)
		}
	}
	if !strings.Contains(check.Guidance, "mio stop") {
		t.Errorf("conflicts guidance = %q, want stop guidance", check.Guidance)
	}
	if after := captureTree(t, f.configDir, f.stateDir); !reflect.DeepEqual(before, after) {
		t.Errorf("doctor mutated files:\nbefore=%#v\nafter=%#v", before, after)
	}
}

func TestDoctorInterruptedStatesAndGuidance(t *testing.T) {
	t.Run("pending operation warning", func(t *testing.T) {
		f := newRuntimeFixture(t, "", http.StatusOK, "2s")
		pending := state.Pending{
			Version:           state.Version,
			Operation:         "switch",
			Phase:             "activating",
			Previous:          "0000001",
			PreviousProvider:  "work",
			PreviousSelection: "work",
			Candidate:         "0000098",
			CandidateProvider: "travel",
			IntendedSelection: "travel",
		}
		if err := state.SavePending(f.stateDir, pending); err != nil {
			t.Fatal(err)
		}
		before := captureTree(t, f.configDir, f.stateDir)
		res := f.run(t, "doctor", "--json")
		if res.code != 0 {
			t.Fatalf("doctor exit = %d, want 0 for warning; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		var report app.DoctorReport
		if err := json.Unmarshal([]byte(res.stdout), &report); err != nil {
			t.Fatal(err)
		}
		check := doctorCheckByName(t, report, "interrupted")
		if check.Status != "warning" || !strings.Contains(check.Detail, "interrupted switch operation") || !strings.Contains(check.Detail, "candidate generation 0000098") {
			t.Errorf("interrupted check = %#v", check)
		}
		for _, want := range []string{"mio stop", "mio provider switch travel", "mio doctor"} {
			if !strings.Contains(check.Guidance, want) {
				t.Errorf("interrupted guidance = %q, want %q", check.Guidance, want)
			}
		}
		if after := captureTree(t, f.configDir, f.stateDir); !reflect.DeepEqual(before, after) {
			t.Errorf("doctor mutated pending evidence:\nbefore=%#v\nafter=%#v", before, after)
		}
	})

	t.Run("ambiguous pending candidate ownership", func(t *testing.T) {
		f := newRuntimeFixture(t, "", http.StatusOK, "2s")
		pending := state.Pending{
			Version:           state.Version,
			Operation:         "start",
			Phase:             "activating",
			Candidate:         "0000097",
			CandidateProvider: "work",
			Instance: &state.Instance{
				PID:        os.Getpid(),
				StartedAt:  time.Now().UTC(),
				StartToken: "wrong-pending-token",
				Executable: "/stub/mihomo",
				Arguments:  []string{"-f", "runtime.yaml"},
				UID:        os.Getuid(),
			},
		}
		if err := state.SavePending(f.stateDir, pending); err != nil {
			t.Fatal(err)
		}
		res := f.run(t, "doctor", "--json")
		if res.code != 1 {
			t.Fatalf("doctor exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		var report app.DoctorReport
		if err := json.Unmarshal([]byte(res.stdout), &report); err != nil {
			t.Fatal(err)
		}
		check := doctorCheckByName(t, report, "interrupted")
		if check.Status != "fail" || !strings.Contains(check.Detail, "ambiguous") || !strings.Contains(check.Guidance, "mio stop") {
			t.Errorf("interrupted check = %#v", check)
		}
	})

	t.Run("malformed pending evidence", func(t *testing.T) {
		f := newRuntimeFixture(t, "", http.StatusOK, "2s")
		if err := os.WriteFile(filepath.Join(f.stateDir, "pending.json"), []byte("{bad"), 0o600); err != nil {
			t.Fatal(err)
		}
		res := f.run(t, "doctor", "--json")
		if res.code != 1 {
			t.Fatalf("doctor exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		var report app.DoctorReport
		if err := json.Unmarshal([]byte(res.stdout), &report); err != nil {
			t.Fatal(err)
		}
		check := doctorCheckByName(t, report, "interrupted")
		if check.Status != "fail" || !strings.Contains(check.Detail, "interrupted evidence is unreadable") || !strings.Contains(check.Guidance, "mio stop") {
			t.Errorf("interrupted check = %#v", check)
		}
	})
}

func TestDoctorCachePolicyRedactionAndJSONStability(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "mihomo")
	writeDoctorBinary(t, binary)
	providers := `
proxy-providers:
  work:
    type: http
    url: https://user:URL-SECRET@example.invalid/sub?token=TOKEN-SECRET
    path: ./proxy_providers/work.yaml
    interval: 3600
    header:
      Authorization: ["Bearer HEADER-SECRET"]
  travel:
    type: file
    path: ./proxy_providers/travel.yaml
`
	mioPreferences := "mihomo:\n  binary: " + binary + "\ndns:\n  manage: false\n"
	f := newConfigFixture(t, configBaseFixture, providers, mioPreferences, configCacheFixture)
	if err := state.Save(f.stateDir, state.Record{Version: state.Version, SelectedProvider: "work"}); err != nil {
		t.Fatal(err)
	}

	before := captureTree(t, f.configDir, f.stateDir)
	first := f.run(t, "doctor", "--json")
	if first.code != 0 {
		t.Fatalf("doctor exit = %d, want 0 with warnings; stdout=%q stderr=%q", first.code, first.stdout, first.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(first.stdout), &report); err != nil {
		t.Fatalf("unmarshal doctor JSON: %v\n%s", err, first.stdout)
	}
	policy := doctorCheckByName(t, report, "policy")
	if policy.Status != "pass" || !strings.Contains(policy.Detail, "work") {
		t.Errorf("policy check = %#v, want pass for work", policy)
	}
	cache := doctorCheckByName(t, report, "cache")
	if cache.Status != "warning" || !strings.Contains(cache.Detail, "work: cache fresh") || !strings.Contains(cache.Detail, "travel: cache missing") {
		t.Errorf("cache check = %#v", cache)
	}
	for _, secret := range []string{"URL-SECRET", "TOKEN-SECRET", "HEADER-SECRET", "BASE-SECRET", "CACHE-SECRET"} {
		if strings.Contains(first.stdout, secret) || strings.Contains(first.stderr, secret) {
			t.Errorf("doctor leaked %q; stdout=%q stderr=%q", secret, first.stdout, first.stderr)
		}
	}
	if after := captureTree(t, f.configDir, f.stateDir); !reflect.DeepEqual(before, after) {
		t.Errorf("doctor mutated files:\nbefore=%#v\nafter=%#v", before, after)
	}

	second := f.run(t, "doctor", "--json")
	if second.code != first.code || second.stdout != first.stdout {
		t.Errorf("doctor JSON not stable:\nfirst=%s\nsecond=%s", first.stdout, second.stdout)
	}

	if err := os.WriteFile(f.cachePath, []byte("CACHE-SECRET: [unclosed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	malformed := f.run(t, "doctor", "--json")
	if malformed.code != 1 {
		t.Fatalf("malformed cache doctor exit = %d, want 1; stdout=%q stderr=%q", malformed.code, malformed.stdout, malformed.stderr)
	}
	var malformedReport app.DoctorReport
	if err := json.Unmarshal([]byte(malformed.stdout), &malformedReport); err != nil {
		t.Fatal(err)
	}
	cache = doctorCheckByName(t, malformedReport, "cache")
	if cache.Status != "fail" || !strings.Contains(cache.Detail, "work: cache document is malformed") {
		t.Errorf("malformed cache check = %#v", cache)
	}
	if strings.Contains(malformed.stdout, "CACHE-SECRET") || strings.Contains(malformed.stderr, "CACHE-SECRET") {
		t.Errorf("malformed cache doctor leaked cache content: %s", malformed.stdout)
	}
}

func TestDoctorInvalidPolicyBinaryAndPartialConfig(t *testing.T) {
	t.Run("invalid provider policy", func(t *testing.T) {
		root := t.TempDir()
		home := filepath.Join(root, "home")
		configDir := filepath.Join(root, "config")
		stateDir := filepath.Join(root, "state")
		for _, dir := range []string{home, configDir, stateDir} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		binary := filepath.Join(root, "mihomo")
		writeDoctorBinary(t, binary)
		if err := os.WriteFile(filepath.Join(configDir, "base.yaml"), []byte(configBaseFixture), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(configDir, "providers.yaml"), []byte("proxy-providers:\n  work:\n    type: http\n    url: https://example.invalid/sub?token=SECRET-CONFIG-VALUE\n    header:\n      Authorization: SECRET-CONFIG-VALUE\n    x-mio:\n      import:\n        'dns\\q': merge\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(configDir, "mio.yaml"), []byte("mihomo:\n  binary: "+binary+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		res := runCLI(t, []string{"--config-dir", configDir, "doctor", "--json"}, map[string]string{"MIO_STATE_DIR": stateDir}, home, root, "test")
		if res.code != 1 {
			t.Fatalf("doctor exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		var report app.DoctorReport
		if err := json.Unmarshal([]byte(res.stdout), &report); err != nil {
			t.Fatal(err)
		}
		check := doctorCheckByName(t, report, "policy")
		if check.Status != "fail" || !strings.Contains(check.Detail, "providers.yaml is invalid") {
			t.Errorf("policy check = %#v", check)
		}
		if !strings.Contains(check.Guidance, "mio config validate") {
			t.Errorf("policy guidance = %q", check.Guidance)
		}
		if strings.Contains(res.stdout, "SECRET-CONFIG-VALUE") || strings.Contains(res.stderr, "SECRET-CONFIG-VALUE") {
			t.Errorf("doctor leaked raw configuration: %s", res.stdout)
		}
	})

	t.Run("missing binary and partial config", func(t *testing.T) {
		f := newRuntimeFixture(t, "", http.StatusOK, "2s")
		mioPath := filepath.Join(f.configDir, "mio.yaml")
		mioYAML := "mihomo:\n  binary: " + filepath.Join(f.root, "missing-mihomo") + "\n  home: " + filepath.Join(f.home, ".config", "mihomo") + "\ndns:\n  manage: false\n"
		if err := os.WriteFile(mioPath, []byte(mioYAML), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(f.configDir, "base.yaml")); err != nil {
			t.Fatal(err)
		}
		res := f.run(t, "doctor", "--json")
		if res.code != 1 {
			t.Fatalf("doctor exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		var report app.DoctorReport
		if err := json.Unmarshal([]byte(res.stdout), &report); err != nil {
			t.Fatal(err)
		}
		binary := doctorCheckByName(t, report, "binary")
		if binary.Status != "fail" || !strings.Contains(binary.Guidance, "mihomo.binary") {
			t.Errorf("binary check = %#v", binary)
		}
		policy := doctorCheckByName(t, report, "policy")
		if policy.Status != "fail" || !strings.Contains(policy.Detail, "base.yaml is missing") {
			t.Errorf("policy check = %#v", policy)
		}
	})
}

func TestDoctorStaleCacheAndInvalidPreferences(t *testing.T) {
	t.Run("stale cache warning", func(t *testing.T) {
		root := t.TempDir()
		binary := filepath.Join(root, "mihomo")
		writeDoctorBinary(t, binary)
		providers := "proxy-providers:\n  work:\n    type: http\n    path: ./proxy_providers/work.yaml\n    interval: 60\n"
		mioPreferences := "mihomo:\n  binary: " + binary + "\ndns:\n  manage: false\n"
		f := newConfigFixture(t, configBaseFixture, providers, mioPreferences, configCacheFixture)
		if err := state.Save(f.stateDir, state.Record{Version: state.Version, SelectedProvider: "work"}); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-2 * time.Hour)
		if err := os.Chtimes(f.cachePath, old, old); err != nil {
			t.Fatal(err)
		}
		res := f.run(t, "doctor", "--json")
		if res.code != 0 {
			t.Fatalf("doctor exit = %d, want 0; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		var report app.DoctorReport
		if err := json.Unmarshal([]byte(res.stdout), &report); err != nil {
			t.Fatal(err)
		}
		check := doctorCheckByName(t, report, "cache")
		if check.Status != "warning" || !strings.Contains(check.Detail, "work: cache stale") {
			t.Errorf("cache check = %#v, want stale warning", check)
		}
		if !strings.Contains(check.Guidance, "mio provider switch") {
			t.Errorf("cache guidance = %q", check.Guidance)
		}
	})

	t.Run("invalid preferences disclose default fallback", func(t *testing.T) {
		root := t.TempDir()
		binary := filepath.Join(root, "mihomo")
		writeDoctorBinary(t, binary)
		providers := "proxy-providers:\n  work:\n    type: file\n    path: ./proxy_providers/work.yaml\n"
		mioPreferences := "health:\n  bogus: SECRET-MIO-VALUE\n"
		f := newConfigFixture(t, configBaseFixture, providers, mioPreferences, configCacheFixture)
		if err := state.Save(f.stateDir, state.Record{Version: state.Version, SelectedProvider: "work"}); err != nil {
			t.Fatal(err)
		}
		res := f.run(t, "doctor", "--json")
		if res.code != 1 {
			t.Fatalf("doctor exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		var report app.DoctorReport
		if err := json.Unmarshal([]byte(res.stdout), &report); err != nil {
			t.Fatal(err)
		}
		policy := doctorCheckByName(t, report, "policy")
		if policy.Status != "fail" || !strings.Contains(policy.Detail, "mio.yaml is invalid") {
			t.Errorf("policy check = %#v", policy)
		}
		for _, name := range []string{"paths", "cache", "dns"} {
			check := doctorCheckByName(t, report, name)
			if !strings.Contains(check.Detail, "using default preferences") {
				t.Errorf("%s check did not disclose preference fallback: %#v", name, check)
			}
		}
		if strings.Contains(res.stdout, "SECRET-MIO-VALUE") || strings.Contains(res.stderr, "SECRET-MIO-VALUE") {
			t.Errorf("doctor leaked preference value: %s", res.stdout)
		}
	})
}
