package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
	"github.com/GentleTomZerg/mio/internal/subscription"
)

type stubProcess struct {
	inst              mihomo.Instance
	validateCalls     int
	authenticateCalls int
	launchCalls       int
	stopCalls         int
	checkErr          error
	validateErr       error
	authenticateErr   error
	launchErr         error
	stopErr           error
	authenticateHook  func(context.Context) error
	launchOptions     []mihomo.LaunchOptions
	validateHook      func(context.Context, string) error
	launchHook        func(context.Context, string) (mihomo.Instance, error)
	checkHook         func(mihomo.Instance) (platform.ProcessIdentity, error)
	stopHook          func(context.Context, mihomo.Instance) error
	locateHook        func(context.Context, string) ([]mihomo.Instance, error)
	launchedPaths     []string
	launched          map[string]mihomo.Instance
	stopped           []mihomo.Instance
}

func (p *stubProcess) Validate(ctx context.Context, runtimePath string) error {
	p.validateCalls++
	if p.validateHook != nil {
		return p.validateHook(ctx, runtimePath)
	}
	return p.validateErr
}

func (p *stubProcess) Authenticate(ctx context.Context) error {
	p.authenticateCalls++
	if p.authenticateHook != nil {
		return p.authenticateHook(ctx)
	}
	return p.authenticateErr
}

func (p *stubProcess) Launch(ctx context.Context, runtimePath string, opts mihomo.LaunchOptions) (mihomo.Instance, error) {
	p.launchCalls++
	p.launchedPaths = append(p.launchedPaths, runtimePath)
	p.launchOptions = append(p.launchOptions, opts)
	var inst mihomo.Instance
	var err error
	switch {
	case p.launchHook != nil:
		inst, err = p.launchHook(ctx, runtimePath)
	case p.launchErr != nil:
		err = p.launchErr
	default:
		if p.inst.PID == 0 {
			p.inst = mihomo.Instance{PID: 43210, StartedAt: time.Unix(1700000000, 0).UTC(), StartToken: "token", Executable: "/stub/mihomo", Arguments: []string{"-f", "runtime.yaml"}, UID: os.Getuid()}
		}
		inst = p.inst
	}
	if err == nil {
		if p.launched == nil {
			p.launched = make(map[string]mihomo.Instance)
		}
		p.launched[runtimePath] = inst
	}
	return inst, err
}

func (p *stubProcess) Check(inst mihomo.Instance) (platform.ProcessIdentity, error) {
	if p.checkHook != nil {
		return p.checkHook(inst)
	}
	if p.checkErr != nil {
		return platform.ProcessIdentity{}, p.checkErr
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

func (p *stubProcess) Stop(ctx context.Context, inst mihomo.Instance) error {
	p.stopCalls++
	p.stopped = append(p.stopped, inst)
	var err error
	if p.stopHook != nil {
		err = p.stopHook(ctx, inst)
	} else {
		err = p.stopErr
	}
	if err == nil {
		for path, launched := range p.launched {
			if launched.PID == inst.PID && (launched.StartToken == inst.StartToken || launched.StartToken == "" || inst.StartToken == "") {
				delete(p.launched, path)
			}
		}
	}
	return err
}

func (p *stubProcess) Locate(_ context.Context, runtimePath string) ([]mihomo.Instance, error) {
	if p.locateHook != nil {
		return p.locateHook(context.Background(), runtimePath)
	}
	if inst, ok := p.launched[runtimePath]; ok {
		return []mihomo.Instance{inst}, nil
	}
	return nil, nil
}

type stubSubscriptions struct {
	snapshot subscription.Snapshot
	err      error
	calls    int
	provider config.Provider
}

func (s *stubSubscriptions) Ensure(_ context.Context, provider config.Provider) (subscription.Snapshot, error) {
	s.calls++
	s.provider = provider
	return s.snapshot, s.err
}

type appFixture struct {
	paths       config.Paths
	catalog     config.Catalog
	prefs       config.Preferences
	process     *stubProcess
	subs        *stubSubscriptions
	dns         *fakeDNS
	healthCheck func(context.Context, health.Target) health.Result
	tunCheck    TUNCheckFunc
	now         time.Time
	upstream    string
	cachePath   string
}

func newAppFixture(t *testing.T, providersYAML, baseYAML string) *appFixture {
	t.Helper()
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	stateDir := filepath.Join(root, "state")
	upstream := filepath.Join(root, "mihomo")
	for _, dir := range []string{configDir, stateDir, upstream} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "providers.yaml"), []byte(providersYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "base.yaml"), []byte(baseYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := config.LoadProviders(filepath.Join(configDir, "providers.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return &appFixture{
		paths:     config.Paths{ConfigDir: configDir, StateDir: stateDir, UpstreamHome: upstream},
		catalog:   catalog,
		prefs:     config.Preferences{Mihomo: config.MihomoPreferences{Binary: "mihomo", Home: upstream}, Health: config.HealthPreferences{StartupTimeout: time.Second, ProbeTimeout: 100 * time.Millisecond}},
		process:   &stubProcess{},
		subs:      &stubSubscriptions{},
		now:       time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
		upstream:  upstream,
		cachePath: filepath.Join(upstream, "proxy_providers", "work.yaml"),
	}
}

func (f *appFixture) app() *App {
	a := New(f.paths, f.catalog, f.prefs)
	a.Process = f.process
	a.Subscriptions = f.subs
	if f.dns != nil {
		a.DNS = f.dns
	}
	a.Now = func() time.Time { return f.now }
	if f.healthCheck != nil {
		a.HealthCheck = f.healthCheck
	} else {
		a.HealthCheck = passingHealth
	}
	if f.tunCheck != nil {
		a.TUNCheck = f.tunCheck
	}
	return a
}

func passingHealth(context.Context, health.Target) health.Result {
	return health.Result{Checks: []health.CheckResult{
		{Name: "process", Status: health.StatusPass, Detail: "owned process alive"},
		{Name: "controller", Status: health.StatusPass, Detail: "ready"},
		{Name: "provider", Status: health.StatusPass, Detail: "provider loaded"},
		{Name: "proxy", Status: health.StatusPass, Detail: "forwarding verified"},
		{Name: "dashboard", Status: health.StatusPass, Detail: "available"},
	}}
}

const appBaseYAML = `
mixed-port: 7890
bind-address: 127.0.0.1
external-controller: 127.0.0.1:9090
secret: controller-secret
proxy-providers: {}
hosts:
  local.example: 10.0.0.1
rules:
  - MATCH,DIRECT
`

func parseAppNode(t *testing.T, document string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(document), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Kind == yaml.DocumentNode && len(doc.Content) == 1 {
		return doc.Content[0]
	}
	return &doc
}

func TestStartUsesPreparedSnapshotOnceAndReportsStaleCacheAdvisory(t *testing.T) {
	providers := `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
    interval: 3600
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
`
	f := newAppFixture(t, providers, appBaseYAML)
	// Put a different disk document in place to prove Start reuses the
	// snapshot returned by Ensure instead of reading the cache a second time.
	if err := os.MkdirAll(filepath.Dir(f.cachePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.cachePath, []byte("hosts:\n  disk.example: 10.9.9.9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	staleModTime := f.now.Add(-2 * time.Hour)
	f.subs.snapshot = subscription.Snapshot{
		Path:     f.cachePath,
		Exists:   true,
		ModTime:  staleModTime,
		Node:     parseAppNode(t, "hosts:\n  snapshot.example: 10.0.0.2\n"),
		Prepared: true,
	}
	if err := state.Save(f.paths.StateDir, state.Record{Version: state.Version, SelectedProvider: "work"}); err != nil {
		t.Fatal(err)
	}

	result, err := f.app().StartDetailed(context.Background(), StartOptions{})
	if err != nil {
		t.Fatalf("StartDetailed() error = %v", err)
	}
	if f.subs.calls != 1 {
		t.Errorf("Ensure calls = %d, want 1", f.subs.calls)
	}
	if f.process.validateCalls != 1 || f.process.launchCalls != 1 {
		t.Errorf("process calls validate=%d launch=%d, want 1/1", f.process.validateCalls, f.process.launchCalls)
	}
	runtime, err := state.ReadRuntime(f.paths.StateDir, result.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(runtime), "snapshot.example: 10.0.0.2") {
		t.Errorf("runtime did not use prepared snapshot:\n%s", runtime)
	}
	if strings.Contains(string(runtime), "disk.example") || strings.Contains(string(runtime), "10.9.9.9") {
		t.Errorf("runtime reread disk cache instead of using Ensure snapshot:\n%s", runtime)
	}
	cacheChecks := 0
	for _, check := range result.Checks {
		if check.Name != "cache" {
			continue
		}
		cacheChecks++
		if check.Status != health.StatusWarning || !strings.Contains(check.Detail, "stale") || !strings.Contains(check.Detail, "2h") {
			t.Errorf("cache check = %#v, want stale advisory age", check)
		}
	}
	if cacheChecks != 1 {
		t.Errorf("cache checks = %d, want 1", cacheChecks)
	}
	foundStale := false
	for _, warning := range result.Warnings {
		if strings.Contains(warning, "cache: stale") {
			foundStale = true
		}
	}
	if !foundStale {
		t.Errorf("warnings = %#v, want stale cache advisory", result.Warnings)
	}
}

func TestStartRequiredPreparationFailureAbortsBeforeAnyMutation(t *testing.T) {
	providers := `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
  travel:
    type: http
    url: https://example.invalid/travel
    path: ./proxy_providers/travel.yaml
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
`
	f := newAppFixture(t, providers, appBaseYAML)
	// Existing working deployment evidence and cache must survive untouched.
	gen, _, err := state.AllocateGeneration(f.paths.StateDir, []byte("previous: runtime\n"))
	if err != nil {
		t.Fatal(err)
	}
	record := state.Record{
		Version:          state.Version,
		SelectedProvider: "work",
		Deployment:       &state.Deployment{Provider: "work", Generation: gen},
	}
	if err := state.Save(f.paths.StateDir, record); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(f.cachePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.cachePath, []byte("hosts:\n  local.example: 10.0.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir, f.cachePath)

	f.subs.err = errors.New("provider activation required (HTTP 403 Forbidden); required imports have no usable cache: hosts")
	_, err = f.app().StartDetailed(context.Background(), StartOptions{Provider: "travel"})
	if err == nil {
		t.Fatal("StartDetailed() expected preparation failure")
	}
	for _, want := range []string{"hosts", "required", "403"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want to contain %q", err.Error(), want)
		}
	}
	if f.subs.calls != 1 {
		t.Errorf("Ensure calls = %d, want 1", f.subs.calls)
	}
	if f.subs.provider.Name != "travel" {
		t.Errorf("Ensure provider = %q, want travel", f.subs.provider.Name)
	}
	if f.process.validateCalls != 0 || f.process.launchCalls != 0 || f.process.stopCalls != 0 {
		t.Errorf("process calls validate=%d launch=%d stop=%d, want none", f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
	}
	after := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir, f.cachePath)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("failed preparation mutated files:\nbefore=%#v\nafter=%#v", before, after)
	}
	loaded, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, record) {
		t.Errorf("state = %#v, want %#v", loaded, record)
	}
	if _, err := state.ReadRuntime(f.paths.StateDir, gen); err != nil {
		t.Errorf("previous generation unreadable: %v", err)
	}
}

func TestStartRunningDeploymentPreservedOnPreparationConflict(t *testing.T) {
	providers := `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
  travel:
    type: http
    url: https://example.invalid/travel
    path: ./proxy_providers/travel.yaml
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
`
	f := newAppFixture(t, providers, appBaseYAML)
	gen, _, err := state.AllocateGeneration(f.paths.StateDir, []byte("active: runtime\n"))
	if err != nil {
		t.Fatal(err)
	}
	live := mihomo.Instance{PID: 43210, StartedAt: f.now.Add(-time.Hour), StartToken: "token", Executable: "/stub/mihomo", Arguments: []string{"-f", "runtime.yaml"}, UID: os.Getuid()}
	record := state.Record{
		Version:          state.Version,
		SelectedProvider: "work",
		Deployment:       &state.Deployment{Provider: "work", Generation: gen},
		Instance:         instanceToState(live),
	}
	if err := state.Save(f.paths.StateDir, record); err != nil {
		t.Fatal(err)
	}
	f.subs.err = fmt.Errorf("should not prepare while another deployment is active")
	_, err = f.app().StartDetailed(context.Background(), StartOptions{Provider: "travel"})
	if err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("StartDetailed() error = %v, want provider conflict", err)
	}
	if f.subs.calls != 0 {
		t.Errorf("Ensure calls = %d, want 0", f.subs.calls)
	}
	if f.process.stopCalls != 0 || f.process.launchCalls != 0 {
		t.Errorf("active process disturbed: stop=%d launch=%d", f.process.stopCalls, f.process.launchCalls)
	}
	loaded, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, record) {
		t.Errorf("active state changed: %#v", loaded)
	}
}

func TestStartOptionalPreparationFallbackRecordsSkippedRules(t *testing.T) {
	providers := `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
    x-mio:
      import:
        hosts:
          mode: merge
          required: false
`
	f := newAppFixture(t, providers, appBaseYAML)
	if err := state.Save(f.paths.StateDir, state.Record{Version: state.Version, SelectedProvider: "work"}); err != nil {
		t.Fatal(err)
	}
	f.subs.snapshot = subscription.Snapshot{
		Path:    f.cachePath,
		Warning: "preparation failed: temporary provider unavailable; optional imports skipped",
	}
	result, err := f.app().StartDetailed(context.Background(), StartOptions{})
	if err != nil {
		t.Fatalf("StartDetailed() error = %v", err)
	}
	if f.subs.calls != 1 {
		t.Errorf("Ensure calls = %d, want 1", f.subs.calls)
	}
	if f.process.launchCalls != 1 {
		t.Errorf("launch calls = %d, want 1", f.process.launchCalls)
	}
	var joined strings.Builder
	for _, warning := range result.Warnings {
		joined.WriteString(warning)
		joined.WriteByte('\n')
	}
	warnings := joined.String()
	for _, want := range []string{"preparation failed", "hosts", "skipped"} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warnings = %q, want to contain %q", warnings, want)
		}
	}
	runtime, err := state.ReadRuntime(f.paths.StateDir, result.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(runtime), "local.example: 10.0.0.1") {
		t.Errorf("runtime missing base hosts after optional skip:\n%s", runtime)
	}
}

func snapshotTree(t *testing.T, roots ...string) map[string]string {
	t.Helper()
	snapshot := make(map[string]string)
	for _, root := range roots {
		info, err := os.Stat(root)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			t.Fatal(err)
		}
		if !info.IsDir() {
			data, err := os.ReadFile(root)
			if err != nil {
				t.Fatal(err)
			}
			snapshot[root] = fmt.Sprintf("%o:%s", info.Mode().Perm(), data)
			continue
		}
		err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if entry.IsDir() {
				snapshot[filepath.Join(root, rel)+"/"] = "dir"
				return nil
			}
			// The mutation lock is created before preparation and is not state.
			if entry.Name() == "mio.lock" {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			snapshot[path] = fmt.Sprintf("%s:%s", info.Mode().Perm(), data)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return snapshot
}
