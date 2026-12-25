package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/GentleTomZerg/mio/internal/app"
	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
)

const runtimeProvidersFixture = `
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

type runtimeControllerState struct {
	mu              sync.Mutex
	secret          string
	providerProxies map[string]int
	providerCalls   int
	readyAfterCalls int
	dashboardStatus int
}

func (s *runtimeControllerState) handler(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		if s.secret != "" && r.Header.Get("Authorization") != "Bearer "+s.secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/version":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"version":"test"}`))
		case "/providers/proxies":
			s.mu.Lock()
			s.providerCalls++
			calls := s.providerCalls
			readyAfter := s.readyAfterCalls
			counts := make(map[string]int, len(s.providerProxies))
			for name, count := range s.providerProxies {
				counts[name] = count
			}
			s.mu.Unlock()
			if readyAfter > 0 && calls < readyAfter {
				for name := range counts {
					counts[name] = 0
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(providerResponse(counts)))
		case "/ui/":
			status := s.dashboardStatus
			if status == 0 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func providerResponse(counts map[string]int) string {
	names := []string{"work", "travel"}
	parts := make([]string, 0, len(names))
	for _, name := range names {
		count := counts[name]
		nodes := make([]string, 0, count)
		for i := 0; i < count; i++ {
			nodes = append(nodes, fmt.Sprintf(`{"name":"node-%d"}`, i))
		}
		parts = append(parts, fmt.Sprintf(`%q:{"proxies":[%s]}`, name, strings.Join(nodes, ",")))
	}
	return "{\"providers\":{" + strings.Join(parts, ",") + "}}"
}

type runtimeFixture struct {
	root       string
	home       string
	configDir  string
	stateDir   string
	cwd        string
	env        map[string]string
	binary     string
	argsFile   string
	pidFile    string
	controller *runtimeControllerState
	proxyCode  *atomic.Int32
}

func newRuntimeFixture(t *testing.T, stubBody string, dashboardStatus int, startupTimeout string) *runtimeFixture {
	t.Helper()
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
	upstreamHome := filepath.Join(home, ".config", "mihomo")
	for _, provider := range []string{"work", "travel"} {
		cachePath := filepath.Join(upstreamHome, "proxy_providers", provider+".yaml")
		if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cachePath, []byte("proxies: []\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	controllerState := &runtimeControllerState{
		secret:          "controller-secret",
		providerProxies: map[string]int{"work": 1, "travel": 1},
		dashboardStatus: dashboardStatus,
	}
	controllerServer := httptest.NewServer(controllerState.handler(t))
	t.Cleanup(controllerServer.Close)
	proxyCode := &atomic.Int32{}
	proxyCode.Store(http.StatusNoContent)
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(proxyCode.Load()))
	}))
	t.Cleanup(proxyServer.Close)

	controllerURL, err := url.Parse(controllerServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxyURL, err := url.Parse(proxyServer.URL)
	if err != nil {
		t.Fatal(err)
	}

	argsFile := filepath.Join(root, "args.txt")
	pidFile := filepath.Join(root, "pid.txt")
	if stubBody == "" {
		stubBody = `
if [ "$1" = "-t" ]; then
  exit 0
fi
printf '%s\n' "$@" > "` + argsFile + `"
echo $$ > "` + pidFile + `"
trap 'exit 0' TERM
while true; do sleep 0.05; done
`
	}
	binary := filepath.Join(root, "stub-mihomo")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n"+stubBody), 0o755); err != nil {
		t.Fatal(err)
	}

	base := fmt.Sprintf(`mixed-port: %s
bind-address: 127.0.0.1
external-controller: %s
secret: controller-secret
external-ui: ui
proxy-providers: {}
proxies: []
rules: []
`, proxyURL.Port(), controllerURL.Host)
	if err := os.WriteFile(filepath.Join(configDir, "base.yaml"), []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "providers.yaml"), []byte(runtimeProvidersFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	if startupTimeout == "" {
		startupTimeout = "2s"
	}
	mioYAML := fmt.Sprintf(`mihomo:
  binary: %s
  home: %s
health:
  startup-timeout: %s
  probe-timeout: 500ms
  probes:
    - http://probe.invalid/generate_204
dns:
  manage: false
`, binary, upstreamHome, startupTimeout)
	if err := os.WriteFile(filepath.Join(configDir, "mio.yaml"), []byte(mioYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &runtimeFixture{
		root:       root,
		home:       home,
		configDir:  configDir,
		stateDir:   stateDir,
		cwd:        cwd,
		env:        map[string]string{"MIO_STATE_DIR": stateDir},
		binary:     binary,
		argsFile:   argsFile,
		pidFile:    pidFile,
		controller: controllerState,
		proxyCode:  proxyCode,
	}
	if err := state.Save(stateDir, state.Record{Version: state.Version, SelectedProvider: "work"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		f.cleanupProcesses()
	})
	return f
}

func (f *runtimeFixture) cleanupProcesses() {
	pids := make(map[int]struct{})
	if record, err := state.Load(f.stateDir); err == nil && record.Instance != nil {
		pids[record.Instance.PID] = struct{}{}
	}
	if data, err := os.ReadFile(f.pidFile); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			pids[pid] = struct{}{}
		}
	}
	for pid := range pids {
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func (f *runtimeFixture) run(t *testing.T, args ...string) runResult {
	t.Helper()
	full := append([]string{"--config-dir", f.configDir}, args...)
	return runCLI(t, full, f.env, f.home, f.cwd, "test")
}

func (f *runtimeFixture) writeState(t *testing.T, record state.Record) {
	t.Helper()
	if err := state.Save(f.stateDir, record); err != nil {
		t.Fatal(err)
	}
}

func (f *runtimeFixture) waitForPIDFile(t *testing.T) int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		data, err := os.ReadFile(f.pidFile)
		if err == nil {
			pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
			if parseErr == nil {
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid file was not written: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRuntimeStartStatusStopEndToEnd(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	f.writeState(t, state.Record{Version: state.Version, SelectedProvider: "work"})

	start := f.run(t, "start")
	if start.code != 0 {
		t.Fatalf("start exit = %d; stdout=%q stderr=%q", start.code, start.stdout, start.stderr)
	}
	if start.stderr != "" {
		t.Errorf("start stderr = %q, want empty", start.stderr)
	}
	if !strings.Contains(start.stdout, "Started provider work") || !strings.Contains(start.stdout, "generation 0000001") {
		t.Errorf("start stdout = %q", start.stdout)
	}
	pid := f.waitForPIDFile(t)

	record, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "work" || record.Deployment == nil || record.Deployment.Provider != "work" || record.Deployment.Generation != "0000001" {
		t.Fatalf("state = %#v", record)
	}
	if record.Instance == nil || record.Instance.PID != pid || record.Instance.StartToken == "" || record.Instance.Executable == "" || len(record.Instance.Arguments) == 0 {
		t.Fatalf("instance identity = %#v", record.Instance)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "pending.json")); !os.IsNotExist(err) {
		t.Errorf("pending.json exists after start: %v", err)
	}
	runtimePath := filepath.Join(f.stateDir, "generations", "0000001", "runtime.yaml")
	runtimeData, err := os.ReadFile(runtimePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(runtimeData), "work:") || strings.Contains(string(runtimeData), "travel:") {
		t.Errorf("runtime provider content unexpected:\n%s", runtimeData)
	}
	assertRuntimeMode(t, f.stateDir, 0o700)
	assertRuntimeMode(t, filepath.Join(f.stateDir, "state.json"), 0o600)
	assertRuntimeMode(t, filepath.Join(f.stateDir, "mio.lock"), 0o600)
	assertRuntimeMode(t, filepath.Join(f.stateDir, "generations"), 0o700)
	assertRuntimeMode(t, filepath.Join(f.stateDir, "generations", "0000001"), 0o700)
	assertRuntimeMode(t, runtimePath, 0o600)
	assertRuntimeMode(t, filepath.Join(f.stateDir, "logs"), 0o700)
	assertRuntimeMode(t, filepath.Join(f.stateDir, "logs", "mihomo.log"), 0o600)

	argsData, err := os.ReadFile(f.argsFile)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(argsData)), "\n")
	wantArgs := []string{"-d", filepath.Join(f.home, ".config", "mihomo"), "-f", runtimePath}
	if !reflect.DeepEqual(args, wantArgs) {
		t.Errorf("launch args = %#v, want %#v", args, wantArgs)
	}

	// JSON status reports live identity, provider, generation, uptime and checks.
	statusJSON := f.run(t, "status", "--json")
	if statusJSON.code != 0 {
		t.Fatalf("status --json exit = %d; stdout=%q stderr=%q", statusJSON.code, statusJSON.stdout, statusJSON.stderr)
	}
	var status app.Status
	if err := json.Unmarshal([]byte(statusJSON.stdout), &status); err != nil {
		t.Fatalf("unmarshal status JSON: %v\n%s", err, statusJSON.stdout)
	}
	if !status.Running || !status.Healthy || status.SelectedProvider != "work" || status.DeployedProvider != "work" || status.Generation != "0000001" {
		t.Errorf("status = %#v", status)
	}
	if status.PID != pid || status.StartedAt == "" || status.UptimeSeconds == nil || *status.UptimeSeconds < 0 {
		t.Errorf("status live facts = %#v", status)
	}
	if status.Interrupted || len(status.InterruptedReasons) != 0 {
		t.Errorf("status interrupted = %v %#v", status.Interrupted, status.InterruptedReasons)
	}
	checkStatuses := map[string]string{}
	checkCounts := map[string]int{}
	for _, check := range status.Checks {
		checkStatuses[check.Name] = check.Status
		checkCounts[check.Name]++
	}
	for _, name := range []string{"cache", "dns", "interrupted"} {
		if checkCounts[name] != 1 {
			t.Errorf("status check %s count = %d, want 1; checks=%#v", name, checkCounts[name], status.Checks)
		}
	}
	for _, name := range []string{"process", "controller", "provider", "proxy", "dashboard"} {
		if checkStatuses[name] != "pass" {
			t.Errorf("status check %s = %q; checks=%#v", name, checkStatuses[name], status.Checks)
		}
	}

	human := f.run(t, "status")
	if human.code != 0 {
		t.Fatalf("status exit = %d; stderr=%q", human.code, human.stderr)
	}
	for _, want := range []string{"Running: yes", "Healthy: yes", "Selected provider: work", "Deployed provider: work", "Generation: 0000001", "PID: " + strconv.Itoa(pid), "Checks:", "proxy: pass", "Interrupted: no"} {
		if !strings.Contains(human.stdout, want) {
			t.Errorf("status stdout = %q, want to contain %q", human.stdout, want)
		}
	}

	// Repeated start is a no-op and does not allocate a generation.
	noop := f.run(t, "start")
	if noop.code != 0 {
		t.Fatalf("no-op start exit = %d; stderr=%q", noop.code, noop.stderr)
	}
	if !strings.Contains(noop.stdout, "already running") || !strings.Contains(noop.stdout, "generation 0000001") {
		t.Errorf("no-op stdout = %q", noop.stdout)
	}
	entries, err := os.ReadDir(filepath.Join(f.stateDir, "generations"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("generations after no-op start = %d, want 1", len(entries))
	}

	// Explicit different provider on a running process conflicts.
	conflict := f.run(t, "start", "--provider", "travel")
	if conflict.code != 1 {
		t.Fatalf("conflict exit = %d, want 1; stdout=%q stderr=%q", conflict.code, conflict.stdout, conflict.stderr)
	}
	for _, want := range []string{"restart", "switch", "travel"} {
		if !strings.Contains(conflict.stderr, want) {
			t.Errorf("conflict stderr = %q, want %q", conflict.stderr, want)
		}
	}
	if _, err := platform.Inspect(pid); err != nil {
		t.Fatalf("conflict signaled running process: %v", err)
	}

	// Stop signals only the owned process and reconciles instance state.
	stop := f.run(t, "stop")
	if stop.code != 0 {
		t.Fatalf("stop exit = %d; stdout=%q stderr=%q", stop.code, stop.stdout, stop.stderr)
	}
	if !strings.Contains(stop.stdout, "Stopped provider work") {
		t.Errorf("stop stdout = %q", stop.stdout)
	}
	if _, err := platform.Inspect(pid); !errors.Is(err, platform.ErrProcessNotFound) {
		t.Errorf("stopped process still alive: %v", err)
	}
	record, err = state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.Instance != nil || record.Deployment == nil || record.Deployment.Provider != "work" || record.Deployment.Generation != "0000001" || record.SelectedProvider != "work" {
		t.Errorf("state after stop = %#v", record)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "pending.json")); !os.IsNotExist(err) {
		t.Errorf("pending.json exists after stop: %v", err)
	}

	// Status is stopped with exit 1 but still emits one JSON document.
	stoppedJSON := f.run(t, "status", "--json")
	if stoppedJSON.code != 1 {
		t.Fatalf("stopped status exit = %d, want 1; stdout=%q stderr=%q", stoppedJSON.code, stoppedJSON.stdout, stoppedJSON.stderr)
	}
	var stoppedStatus app.Status
	if err := json.Unmarshal([]byte(stoppedJSON.stdout), &stoppedStatus); err != nil {
		t.Fatalf("unmarshal stopped status JSON: %v\n%s", err, stoppedJSON.stdout)
	}
	if stoppedStatus.Running || stoppedStatus.Healthy || stoppedStatus.DeployedProvider != "work" || stoppedStatus.Generation != "0000001" {
		t.Errorf("stopped status = %#v", stoppedStatus)
	}
	if len(stoppedStatus.Checks) == 0 || stoppedStatus.Checks[0].Name != "process" || stoppedStatus.Checks[0].Status != "fail" {
		t.Errorf("stopped checks = %#v", stoppedStatus.Checks)
	}

	// Repeated stop is idempotent.
	stopAgain := f.run(t, "stop")
	if stopAgain.code != 0 {
		t.Fatalf("repeated stop exit = %d; stdout=%q stderr=%q", stopAgain.code, stopAgain.stdout, stopAgain.stderr)
	}
	if !strings.Contains(stopAgain.stdout, "already stopped") {
		t.Errorf("repeated stop stdout = %q", stopAgain.stdout)
	}

	// Temporary start keeps persisted selection while deploying travel.
	tempStart := f.run(t, "start", "--provider", "travel")
	if tempStart.code != 0 {
		t.Fatalf("temporary start exit = %d; stdout=%q stderr=%q", tempStart.code, tempStart.stdout, tempStart.stderr)
	}
	if !strings.Contains(tempStart.stdout, "Started provider travel") || !strings.Contains(tempStart.stdout, "generation 0000002") {
		t.Errorf("temporary start stdout = %q", tempStart.stdout)
	}
	record, err = state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.SelectedProvider != "work" || record.Deployment == nil || record.Deployment.Provider != "travel" || record.Deployment.Generation != "0000002" || record.PreviousGeneration != "0000001" {
		t.Errorf("state after temporary start = %#v", record)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "generations", "0000001", "runtime.yaml")); err != nil {
		t.Errorf("previous generation missing: %v", err)
	}

	currentJSON := f.run(t, "provider", "current", "--json")
	if currentJSON.code != 0 {
		t.Fatalf("provider current --json exit = %d; stderr=%q", currentJSON.code, currentJSON.stderr)
	}
	var current providerCurrentView
	if err := json.Unmarshal([]byte(currentJSON.stdout), &current); err != nil {
		t.Fatalf("unmarshal provider current: %v\n%s", err, currentJSON.stdout)
	}
	if current.SelectedProvider != "work" || current.DeployedProvider == nil || *current.DeployedProvider != "travel" {
		t.Errorf("provider current = %#v", current)
	}
	currentHuman := f.run(t, "provider", "current")
	if currentHuman.code != 0 {
		t.Fatalf("provider current exit = %d; stderr=%q", currentHuman.code, currentHuman.stderr)
	}
	if !strings.Contains(currentHuman.stdout, "work") || !strings.Contains(currentHuman.stdout, "travel") {
		t.Errorf("provider current stdout = %q", currentHuman.stdout)
	}

	if res := f.run(t, "stop"); res.code != 0 {
		t.Fatalf("final stop exit = %d; stderr=%q", res.code, res.stderr)
	}
	stoppedCurrent := f.run(t, "provider", "current", "--json")
	var stoppedView providerCurrentView
	if err := json.Unmarshal([]byte(stoppedCurrent.stdout), &stoppedView); err != nil {
		t.Fatal(err)
	}
	if stoppedView.DeployedProvider != nil {
		t.Errorf("provider current after stop deployed = %v, want nil", *stoppedView.DeployedProvider)
	}
}

func TestRuntimeReadinessFailuresCleanUp(t *testing.T) {
	t.Run("provider never loads", func(t *testing.T) {
		f := newRuntimeFixture(t, "", http.StatusOK, "200ms")
		f.controller.mu.Lock()
		f.controller.providerProxies = map[string]int{"work": 0, "travel": 0}
		f.controller.mu.Unlock()
		res := f.run(t, "start")
		if res.code != 1 {
			t.Fatalf("exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		if !strings.Contains(res.stderr, "provider") {
			t.Errorf("stderr = %q, want provider failure", res.stderr)
		}
		assertRuntimeUncommitted(t, f)
	})

	t.Run("proxy forwarding fails", func(t *testing.T) {
		f := newRuntimeFixture(t, "", http.StatusOK, "200ms")
		f.proxyCode.Store(http.StatusBadGateway)
		res := f.run(t, "start")
		if res.code != 1 {
			t.Fatalf("exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		if !strings.Contains(res.stderr, "proxy") {
			t.Errorf("stderr = %q, want proxy failure", res.stderr)
		}
		assertRuntimeUncommitted(t, f)
	})

	t.Run("validation fails before launch", func(t *testing.T) {
		f := newRuntimeFixture(t, "exit 3\n", http.StatusOK, "200ms")
		res := f.run(t, "start")
		if res.code != 1 {
			t.Fatalf("exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		if !strings.Contains(res.stderr, "validation") {
			t.Errorf("stderr = %q, want validation failure", res.stderr)
		}
		assertRuntimeUncommitted(t, f)
		if _, err := os.Stat(f.argsFile); !os.IsNotExist(err) {
			t.Errorf("launch happened despite validation failure: %v", err)
		}
	})

	t.Run("controller auth fails", func(t *testing.T) {
		f := newRuntimeFixture(t, "", http.StatusOK, "200ms")
		f.controller.mu.Lock()
		f.controller.secret = "different-secret"
		f.controller.mu.Unlock()
		res := f.run(t, "start")
		if res.code != 1 {
			t.Fatalf("exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		if !strings.Contains(res.stderr, "controller") {
			t.Errorf("stderr = %q, want controller failure", res.stderr)
		}
		assertRuntimeUncommitted(t, f)
	})
}

func assertRuntimeUncommitted(t *testing.T, f *runtimeFixture) {
	t.Helper()
	record, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.Deployment != nil || record.Instance != nil {
		t.Errorf("failed start committed state: %#v", record)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "pending.json")); !os.IsNotExist(err) {
		t.Errorf("pending.json exists after failed start: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(f.stateDir, "generations"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("failed start left generations: %v", entries)
	}
	if data, err := os.ReadFile(f.pidFile); err == nil {
		pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		if pid > 0 {
			deadline := time.Now().Add(2 * time.Second)
			for {
				_, inspectErr := platform.Inspect(pid)
				if errors.Is(inspectErr, platform.ErrProcessNotFound) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("failed start left child pid %d running: %v", pid, inspectErr)
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
	}
}

func TestRuntimeWarningsSucceedWithManagedDNSDisabled(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusNotFound, "2s")
	// Make the cache stale to surface a warning while DNS management is
	// explicitly disabled in the fixture.
	cachePath := filepath.Join(f.home, ".config", "mihomo", "proxy_providers", "work.yaml")
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(cachePath, old, old); err != nil {
		t.Fatal(err)
	}
	f.writeState(t, state.Record{Version: state.Version, SelectedProvider: "work"})

	res := f.run(t, "start")
	if res.code != 0 {
		t.Fatalf("warning start exit = %d; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	for _, want := range []string{"Warning: dashboard", "Warning: cache"} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("start stdout = %q, want %q", res.stdout, want)
		}
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "dns.json")); !os.IsNotExist(err) {
		t.Errorf("disabled DNS management wrote dns.json: %v", err)
	}

	statusJSON := f.run(t, "status", "--json")
	if statusJSON.code != 0 {
		t.Fatalf("warning status exit = %d; stdout=%q stderr=%q", statusJSON.code, statusJSON.stdout, statusJSON.stderr)
	}
	var status app.Status
	if err := json.Unmarshal([]byte(statusJSON.stdout), &status); err != nil {
		t.Fatal(err)
	}
	if !status.Running || !status.Healthy {
		t.Errorf("warning status = running:%v healthy:%v checks:%#v", status.Running, status.Healthy, status.Checks)
	}
	for _, want := range []string{"dashboard", "cache"} {
		found := false
		for _, check := range status.Checks {
			if check.Name == want && check.Status == "warning" {
				found = true
			}
		}
		if !found {
			t.Errorf("status missing warning check %q: %#v", want, status.Checks)
		}
	}
	dnsInfo := false
	for _, check := range status.Checks {
		if check.Name == "dns" && check.Status == "info" && strings.Contains(check.Detail, "disabled") {
			dnsInfo = true
		}
	}
	if !dnsInfo {
		t.Errorf("status missing disabled dns info check: %#v", status.Checks)
	}
	if len(status.Warnings) < 2 {
		t.Errorf("status warnings = %#v", status.Warnings)
	}
	if res := f.run(t, "stop"); res.code != 0 {
		t.Fatalf("stop exit = %d; stderr=%q", res.code, res.stderr)
	}
}

func TestRuntimeLockContentionAndStaleLockFile(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	f.writeState(t, state.Record{Version: state.Version, SelectedProvider: "work"})

	lock, err := state.AcquireLock(f.stateDir, "start")
	if err != nil {
		t.Fatal(err)
	}
	res := f.run(t, "start")
	if res.code != 1 {
		t.Fatalf("contended start exit = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	for _, want := range []string{"start", "pid", strconv.Itoa(os.Getpid())} {
		if !strings.Contains(res.stderr, want) {
			t.Errorf("contention stderr = %q, want %q", res.stderr, want)
		}
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}

	// A stale metadata file without the kernel lock does not block mutation.
	if err := os.WriteFile(filepath.Join(f.stateDir, "mio.lock"), []byte(`{"operation":"stale","pid":999999}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res = f.run(t, "start")
	if res.code != 0 {
		t.Fatalf("start over stale lock exit = %d; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if res := f.run(t, "stop"); res.code != 0 {
		t.Fatalf("stop exit = %d; stderr=%q", res.code, res.stderr)
	}
}

func TestRuntimeForeignProcessNeverAdoptedOrSignaled(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	replaceMihomoWithCompiledStub(t, f)
	f.writeState(t, state.Record{Version: state.Version, SelectedProvider: "work"})
	if res := f.run(t, "start"); res.code != 0 {
		t.Fatalf("start exit = %d; stderr=%q", res.code, res.stderr)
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
	copiedInstance := *record.Instance
	copiedInstance.PID = foreignPID
	tampered.Instance = &copiedInstance
	if err := state.Save(f.stateDir, tampered); err != nil {
		t.Fatal(err)
	}

	stop := f.run(t, "stop")
	if stop.code != 1 {
		t.Fatalf("foreign stop exit = %d, want 1; stdout=%q stderr=%q", stop.code, stop.stdout, stop.stderr)
	}
	if !strings.Contains(stop.stderr, "identity") && !strings.Contains(stop.stderr, "foreign") {
		t.Errorf("foreign stop stderr = %q", stop.stderr)
	}
	if _, err := platform.Inspect(foreignPID); err != nil {
		t.Errorf("foreign process was signaled: %v", err)
	}
	if _, err := platform.Inspect(ownedPID); err == nil || !errors.Is(err, platform.ErrProcessNotFound) {
		t.Errorf("verified owned process was not cleaned during partial stop: %v", err)
	}

	// Restore the real instance and verify stop still works.
	if err := state.Save(f.stateDir, record); err != nil {
		t.Fatal(err)
	}
	if res := f.run(t, "stop"); res.code != 0 {
		t.Fatalf("restored stop exit = %d; stderr=%q", res.code, res.stderr)
	}
}

func TestRuntimeExitDetectionAndReconciliation(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	f.writeState(t, state.Record{Version: state.Version, SelectedProvider: "work"})
	if res := f.run(t, "start"); res.code != 0 {
		t.Fatalf("start exit = %d; stderr=%q", res.code, res.stderr)
	}
	record, err := state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	pid := record.Instance.PID
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, err := platform.Inspect(pid)
		if errors.Is(err, platform.ErrProcessNotFound) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("owned process did not exit: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	statusJSON := f.run(t, "status", "--json")
	if statusJSON.code != 1 {
		t.Fatalf("status after exit exit = %d, want 1; stdout=%q stderr=%q", statusJSON.code, statusJSON.stdout, statusJSON.stderr)
	}
	var status app.Status
	if err := json.Unmarshal([]byte(statusJSON.stdout), &status); err != nil {
		t.Fatalf("unmarshal status: %v\n%s", err, statusJSON.stdout)
	}
	if status.Running || status.Healthy || !status.Interrupted {
		t.Errorf("status after exit = %#v", status)
	}

	stop := f.run(t, "stop")
	if stop.code != 0 {
		t.Fatalf("reconcile stop exit = %d; stdout=%q stderr=%q", stop.code, stop.stdout, stop.stderr)
	}
	record, err = state.Load(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if record.Instance != nil || record.Deployment == nil {
		t.Errorf("state after reconcile = %#v", record)
	}
}

func TestRuntimeStatusReadOnly(t *testing.T) {
	f := newRuntimeFixture(t, "", http.StatusOK, "2s")
	f.writeState(t, state.Record{Version: state.Version, SelectedProvider: "work"})
	before := captureTree(t, f.configDir, f.stateDir)
	res := f.run(t, "status", "--json")
	if res.code != 1 {
		t.Fatalf("stopped status exit = %d, want 1", res.code)
	}
	if after := captureTree(t, f.configDir, f.stateDir); !reflect.DeepEqual(before, after) {
		t.Errorf("status mutated state:\nbefore=%#v\nafter=%#v", before, after)
	}

	if start := f.run(t, "start"); start.code != 0 {
		t.Fatalf("start exit = %d; stderr=%q", start.code, start.stderr)
	}
	before = captureTree(t, f.configDir, f.stateDir)
	res = f.run(t, "status", "--json")
	if res.code != 0 {
		t.Fatalf("running status exit = %d; stderr=%q", res.code, res.stderr)
	}
	if after := captureTree(t, f.configDir, f.stateDir); !reflect.DeepEqual(before, after) {
		t.Errorf("status mutated running state:\nbefore=%#v\nafter=%#v", before, after)
	}
	if res := f.run(t, "stop"); res.code != 0 {
		t.Fatalf("stop exit = %d; stderr=%q", res.code, res.stderr)
	}
}

func TestRuntimeUsageErrorsAndHelp(t *testing.T) {
	root := t.TempDir()
	help := runCLI(t, []string{"--help"}, nil, filepath.Join(root, "home"), root, "test")
	if help.code != 0 {
		t.Fatalf("help exit = %d; stderr=%q", help.code, help.stderr)
	}
	for _, want := range []string{"start", "status", "stop"} {
		if !strings.Contains(help.stdout, want) {
			t.Errorf("help stdout = %q, want %q", help.stdout, want)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "home")); !os.IsNotExist(err) {
		t.Errorf("help created home directory: %v", err)
	}
	for _, args := range [][]string{
		{"start", "extra"},
		{"start", "--provider"},
		{"start", "--provider", ""},
		{"start", "--bogus"},
		{"stop", "extra"},
		{"stop", "--bogus"},
		{"status", "extra"},
		{"status", "--bogus"},
	} {
		res := runCLI(t, args, nil, filepath.Join(root, "home"), root, "test")
		if res.code != 2 {
			t.Errorf("args %v exit = %d, want 2; stdout=%q stderr=%q", args, res.code, res.stdout, res.stderr)
		}
	}
}

func assertRuntimeMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s permissions = %o, want %o", path, got, want)
	}
}
