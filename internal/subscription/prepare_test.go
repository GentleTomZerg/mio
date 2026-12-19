package subscription

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/mihomo"
)

type fakeProcess struct {
	mu           sync.Mutex
	validateFn   func(context.Context, string) error
	launchFn     func(context.Context, string) (mihomo.Instance, error)
	validateCall int
	launchCall   int
	stopCall     int
}

func (f *fakeProcess) Validate(ctx context.Context, runtimePath string) error {
	f.mu.Lock()
	f.validateCall++
	f.mu.Unlock()
	if f.validateFn != nil {
		return f.validateFn(ctx, runtimePath)
	}
	return nil
}

func (f *fakeProcess) Launch(ctx context.Context, runtimePath string, _ mihomo.LaunchOptions) (mihomo.Instance, error) {
	f.mu.Lock()
	f.launchCall++
	f.mu.Unlock()
	if f.launchFn != nil {
		return f.launchFn(ctx, runtimePath)
	}
	return mihomo.Instance{PID: 4242, StartToken: "token", Executable: "/fake/mihomo", Arguments: []string{"-f", runtimePath}, UID: os.Getuid()}, nil
}

func (f *fakeProcess) Stop(_ context.Context, _ mihomo.Instance) error {
	f.mu.Lock()
	f.stopCall++
	f.mu.Unlock()
	return nil
}

func (f *fakeProcess) calls() (validate, launch, stop int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.validateCall, f.launchCall, f.stopCall
}

func loadTestProvider(t *testing.T, document string) config.Provider {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "providers.yaml")
	if err := os.WriteFile(path, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := config.LoadProviders(path)
	if err != nil {
		t.Fatalf("LoadProviders() error = %v", err)
	}
	if len(catalog.Providers) != 1 {
		t.Fatalf("providers = %d, want 1", len(catalog.Providers))
	}
	return catalog.Providers[0]
}

func testManager(t *testing.T, upstream string) (*Manager, string) {
	t.Helper()
	base := filepath.Join(t.TempDir(), "tmp")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	m := NewManager("mihomo", upstream, 2*time.Second)
	m.makeTempDir = func() (string, error) {
		return os.MkdirTemp(base, "run-")
	}
	return m, base
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	if len(entries) != 0 {
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Errorf("leftover temporary entries in %s: %v", dir, names)
	}
}

func writeTestCache(t *testing.T, path, content string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if age > 0 {
		mtime := time.Now().Add(-age)
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEnsureReusesValidStaleCacheOnceWithoutPreparation(t *testing.T) {
	upstream := filepath.Join(t.TempDir(), "mihomo")
	provider := loadTestProvider(t, `
proxy-providers:
  work:
    type: http
    url: https://user:SECRET@example.invalid/work?token=SECRET
    path: ./proxy_providers/work.yaml
    header:
      User-Agent: [clash.meta]
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
`)
	cachePath := filepath.Join(upstream, "proxy_providers", "work.yaml")
	content := "proxies:\n  - name: node\nhosts:\n  remote.example: 10.0.0.2\n"
	writeTestCache(t, cachePath, content, 2*time.Hour)
	infoBefore, err := os.Stat(cachePath)
	if err != nil {
		t.Fatal(err)
	}

	m, tempBase := testManager(t, upstream)
	m.processFor = func(string) processAdapter {
		t.Fatal("preparation process must not be created for a valid cache")
		return nil
	}
	snapshot, err := m.Ensure(context.Background(), provider)
	if err != nil {
		t.Fatalf("Ensure() error = %v", err)
	}
	if !snapshot.Exists || snapshot.Node == nil || snapshot.Path != cachePath {
		t.Fatalf("snapshot = %#v", snapshot)
	}
	if snapshot.Prepared {
		t.Error("snapshot.Prepared = true for cache reuse")
	}
	if !snapshot.ModTime.Equal(infoBefore.ModTime()) {
		t.Errorf("ModTime = %v, want %v", snapshot.ModTime, infoBefore.ModTime())
	}
	if age := time.Since(snapshot.ModTime); age < 2*time.Hour-time.Minute {
		t.Errorf("advisory age = %v, want about 2h", age)
	}
	got, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != content {
		t.Errorf("cache content changed:\n%s", got)
	}
	assertEmptyDir(t, tempBase)
}

func TestEnsureMissingLocalFileFailsWithExpectedLocation(t *testing.T) {
	upstream := filepath.Join(t.TempDir(), "mihomo")
	provider := loadTestProvider(t, `
proxy-providers:
  local:
    type: file
    path: ./proxy_providers/local.yaml
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
`)
	m, tempBase := testManager(t, upstream)
	m.processFor = func(string) processAdapter {
		t.Fatal("local file provider must not be prepared through mihomo")
		return nil
	}
	_, err := m.Ensure(context.Background(), provider)
	if err == nil {
		t.Fatal("Ensure() expected missing local file error")
	}
	wantPath := filepath.Join(upstream, "proxy_providers", "local.yaml")
	for _, want := range []string{wantPath, "missing", "hosts", "required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want to contain %q", err.Error(), want)
		}
	}
	assertEmptyDir(t, tempBase)
}

func TestEnsureMalformedLocalFileFailsBeforeActivation(t *testing.T) {
	upstream := filepath.Join(t.TempDir(), "mihomo")
	provider := loadTestProvider(t, `
proxy-providers:
  local:
    type: file
    path: ./proxy_providers/local.yaml
`)
	cachePath := filepath.Join(upstream, "proxy_providers", "local.yaml")
	writeTestCache(t, cachePath, "[unclosed\n", 0)
	before, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	m, tempBase := testManager(t, upstream)
	m.processFor = func(string) processAdapter {
		t.Fatal("local file provider must not be prepared through mihomo")
		return nil
	}
	_, err = m.Ensure(context.Background(), provider)
	if err == nil {
		t.Fatal("Ensure() expected malformed local file error")
	}
	for _, want := range []string{cachePath, "parse"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want to contain %q", err.Error(), want)
		}
	}
	if !errors.Is(err, ErrCacheMalformed) {
		t.Errorf("errors.Is(err, ErrCacheMalformed) = false; err=%v", err)
	}
	after, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("malformed local cache changed from %q to %q", before, after)
	}
	assertEmptyDir(t, tempBase)
}

func TestEnsureMissingRemoteWithoutImportsDoesNotPrepare(t *testing.T) {
	upstream := filepath.Join(t.TempDir(), "mihomo")
	provider := loadTestProvider(t, `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
`)
	m, tempBase := testManager(t, upstream)
	m.processFor = func(string) processAdapter {
		t.Fatal("no-import missing cache must be left for ordinary start")
		return nil
	}
	snapshot, err := m.Ensure(context.Background(), provider)
	if err != nil {
		t.Fatalf("Ensure() error = %v", err)
	}
	wantPath := filepath.Join(upstream, "proxy_providers", "work.yaml")
	if snapshot.Path != wantPath || snapshot.Exists || snapshot.Node != nil || snapshot.Warning != "" {
		t.Errorf("snapshot = %#v", snapshot)
	}
	assertEmptyDir(t, tempBase)
}

func TestEnsureMalformedRemotePreparesAndInstallsVerbatimCache(t *testing.T) {
	upstream := filepath.Join(t.TempDir(), "mihomo")
	provider := loadTestProvider(t, `
proxy-providers:
  work:
    type: http
    url: https://user:SECRET@example.invalid/work?token=SECRET
    path: ./proxy_providers/work.yaml
    interval: 3600
    header:
      Authorization: ["Bearer HEADER-SECRET"]
      User-Agent: [clash.meta]
    health-check:
      enable: true
      interval: 300
      url: https://www.gstatic.com/generate_204
    filter: "(?i)work"
    upstream-extra:
      keep: true
    x-mio:
      import:
        hosts: merge
`)
	realPath := filepath.Join(upstream, "proxy_providers", "work.yaml")
	writeTestCache(t, realPath, "proxies: [broken\n", 0)
	oldBefore, err := os.ReadFile(realPath)
	if err != nil {
		t.Fatal(err)
	}
	prepared := "proxies:\n  - name: node\nhosts:\n  remote.example: 10.0.0.2\ndns:\n  nameserver: [8.8.8.8]\n"

	m, tempBase := testManager(t, upstream)
	var fake *fakeProcess
	m.processFor = func(home string) processAdapter {
		fake = &fakeProcess{}
		fake.validateFn = func(_ context.Context, runtimePath string) error {
			data, err := os.ReadFile(runtimePath)
			if err != nil {
				return err
			}
			var doc yaml.Node
			if err := yaml.Unmarshal(data, &doc); err != nil {
				return err
			}
			root := &doc
			if doc.Kind == yaml.DocumentNode && len(doc.Content) == 1 {
				root = doc.Content[0]
			}
			if nodeValue(root, "bind-address") != "127.0.0.1" {
				t.Errorf("isolated bind-address = %q", nodeValue(root, "bind-address"))
			}
			if nodeValue(root, "tun", "enable") != "false" || nodeValue(root, "dns", "enable") != "false" {
				t.Errorf("isolated runtime did not disable tun/dns:\n%s", data)
			}
			if nodeValue(root, "mixed-port") == "" || nodeValue(root, "external-controller") == "" || nodeValue(root, "secret") == "" {
				t.Errorf("isolated runtime missing unique endpoints:\n%s", data)
			}
			providers := mappingNode(root, "proxy-providers")
			if providers == nil || mappingNode(providers, "work") == nil {
				t.Fatalf("isolated runtime missing work provider:\n%s", data)
			}
			work := mappingNode(providers, "work")
			if got := nodeValue(work, "path"); got != "./proxy_providers/provider.yaml" {
				t.Errorf("isolated provider path = %q, want ./proxy_providers/provider.yaml", got)
			}
			if got := nodeValue(work, "url"); got != "https://user:SECRET@example.invalid/work?token=SECRET" {
				t.Errorf("isolated url = %q", got)
			}
			if got := nodeValue(work, "interval"); got != "3600" {
				t.Errorf("isolated interval = %q", got)
			}
			if got := nodeValue(work, "filter"); got != "(?i)work" {
				t.Errorf("isolated filter = %q", got)
			}
			if got := nodeValue(work, "header", "User-Agent"); got == "" {
				t.Errorf("isolated headers not preserved:\n%s", data)
			}
			if got := nodeValue(work, "header", "Authorization"); got == "" {
				t.Errorf("isolated Authorization header not preserved:\n%s", data)
			}
			if got := nodeValue(work, "health-check", "enable"); got != "true" {
				t.Errorf("isolated health-check not preserved:\n%s", data)
			}
			if got := nodeValue(work, "upstream-extra", "keep"); got != "true" {
				t.Errorf("isolated unknown native field not preserved:\n%s", data)
			}
			if mappingNode(work, "x-mio") != nil || strings.Contains(string(data), "x-mio") {
				t.Errorf("isolated runtime contains private metadata:\n%s", data)
			}
			if strings.Contains(string(data), realPath) {
				t.Errorf("isolated runtime references real cache path %s:\n%s", realPath, data)
			}
			if info, err := os.Stat(runtimePath); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("isolated runtime mode = %v, err=%v", info, err)
			}
			return nil
		}
		fake.launchFn = func(_ context.Context, runtimePath string) (mihomo.Instance, error) {
			cachePath := filepath.Join(home, "proxy_providers", "provider.yaml")
			if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
				return mihomo.Instance{}, err
			}
			if err := os.WriteFile(cachePath, []byte(prepared), 0o644); err != nil {
				return mihomo.Instance{}, err
			}
			return mihomo.Instance{PID: 4242, StartToken: "token", Executable: "/fake", Arguments: []string{"-f", runtimePath}, UID: os.Getuid()}, nil
		}
		return fake
	}
	m.waitReady = func(ctx context.Context, req readyRequest) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := os.Stat(req.CachePath); err != nil {
			return fmt.Errorf("cache not written at %s: %w", req.CachePath, err)
		}
		return nil
	}

	// The malformed real cache is still untouched while preparation runs.
	snapshot, err := m.Ensure(context.Background(), provider)
	if err != nil {
		t.Fatalf("Ensure() error = %v", err)
	}
	if !snapshot.Exists || snapshot.Node == nil || !snapshot.Prepared || snapshot.Path != realPath {
		t.Fatalf("snapshot = %#v", snapshot)
	}
	if nodeValue(snapshot.Node, "hosts", "remote.example") != "10.0.0.2" {
		t.Errorf("prepared snapshot missing hosts field: %#v", snapshot.Node)
	}
	if fake == nil {
		t.Fatal("preparation process was not created")
	}
	validateCalls, launchCalls, stopCalls := fake.calls()
	if validateCalls != 1 || launchCalls != 1 || stopCalls != 1 {
		t.Errorf("process calls validate=%d launch=%d stop=%d, want 1/1/1", validateCalls, launchCalls, stopCalls)
	}
	got, err := os.ReadFile(realPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != prepared {
		t.Errorf("installed cache = %q, want verbatim %q", got, prepared)
	}
	if string(got) == string(oldBefore) {
		t.Error("malformed cache was not replaced")
	}
	info, err := os.Stat(realPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("installed cache mode = %o, want 600", info.Mode().Perm())
	}
	assertEmptyDir(t, tempBase)
}

func TestEnsurePreparationFailurePreservesExistingCacheAndCleansUp(t *testing.T) {
	tests := []struct {
		name      string
		cache     string
		required  bool
		waitErr   error
		wantError []string
	}{
		{
			name:      "malformed cache with gated remote",
			cache:     "proxies: [broken\n",
			waitErr:   &ActivationError{StatusCode: 403},
			wantError: []string{"activation", "403", "malformed"},
		},
		{
			name:      "missing cache with required import",
			required:  true,
			waitErr:   &ActivationError{StatusCode: 401},
			wantError: []string{"activation", "401", "hosts", "required"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := filepath.Join(t.TempDir(), "mihomo")
			required := "false"
			if tt.required {
				required = "true"
			}
			provider := loadTestProvider(t, fmt.Sprintf(`
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work?token=SECRET
    path: ./proxy_providers/work.yaml
    x-mio:
      import:
        hosts:
          mode: merge
          required: %s
`, required))
			realPath := filepath.Join(upstream, "proxy_providers", "work.yaml")
			if tt.cache != "" {
				writeTestCache(t, realPath, tt.cache, 0)
			}
			m, tempBase := testManager(t, upstream)
			var fake *fakeProcess
			m.processFor = func(home string) processAdapter {
				fake = &fakeProcess{}
				fake.launchFn = func(_ context.Context, runtimePath string) (mihomo.Instance, error) {
					return mihomo.Instance{PID: 4242, StartToken: "token", Executable: "/fake", Arguments: []string{"-f", runtimePath}, UID: os.Getuid()}, nil
				}
				return fake
			}
			m.waitReady = func(ctx context.Context, req readyRequest) error {
				return tt.waitErr
			}
			_, err := m.Ensure(context.Background(), provider)
			if err == nil {
				t.Fatal("Ensure() expected preparation failure")
			}
			for _, want := range tt.wantError {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want to contain %q", err.Error(), want)
				}
			}
			if strings.Contains(err.Error(), "SECRET") {
				t.Errorf("error leaked secret: %q", err.Error())
			}
			if fake == nil {
				t.Fatal("preparation process was not created")
			}
			if _, _, stopCalls := fake.calls(); stopCalls != 1 {
				t.Errorf("stop calls = %d, want 1", stopCalls)
			}
			if tt.cache != "" {
				got, readErr := os.ReadFile(realPath)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if string(got) != tt.cache {
					t.Errorf("existing cache changed from %q to %q", tt.cache, got)
				}
			} else if _, statErr := os.Stat(realPath); !os.IsNotExist(statErr) {
				t.Errorf("failed preparation created cache: %v", statErr)
			}
			assertEmptyDir(t, tempBase)
		})
	}
}

func TestEnsureMissingCacheOptionalImportFallsBackToSkippedRules(t *testing.T) {
	upstream := filepath.Join(t.TempDir(), "mihomo")
	provider := loadTestProvider(t, `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
    x-mio:
      import:
        hosts: merge
`)
	m, tempBase := testManager(t, upstream)
	m.processFor = func(home string) processAdapter {
		return &fakeProcess{}
	}
	m.waitReady = func(context.Context, readyRequest) error {
		return errors.New("temporary provider unavailable")
	}
	snapshot, err := m.Ensure(context.Background(), provider)
	if err != nil {
		t.Fatalf("Ensure() error = %v", err)
	}
	wantPath := filepath.Join(upstream, "proxy_providers", "work.yaml")
	if snapshot.Exists || snapshot.Node != nil || snapshot.Path != wantPath {
		t.Errorf("snapshot = %#v", snapshot)
	}
	for _, want := range []string{"preparation failed", "temporary provider unavailable", "optional imports skipped"} {
		if !strings.Contains(snapshot.Warning, want) {
			t.Errorf("warning = %q, want to contain %q", snapshot.Warning, want)
		}
	}
	if _, statErr := os.Stat(wantPath); !os.IsNotExist(statErr) {
		t.Errorf("optional fallback created cache: %v", statErr)
	}
	assertEmptyDir(t, tempBase)
}

func TestEnsureMissingCacheOptionalImportStillReportsActivationGate(t *testing.T) {
	upstream := filepath.Join(t.TempDir(), "mihomo")
	provider := loadTestProvider(t, `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
    x-mio:
      import:
        hosts: merge
`)
	m, tempBase := testManager(t, upstream)
	m.processFor = func(home string) processAdapter {
		return &fakeProcess{}
	}
	m.waitReady = func(context.Context, readyRequest) error {
		return &ActivationError{StatusCode: 403}
	}
	_, err := m.Ensure(context.Background(), provider)
	if err == nil {
		t.Fatal("Ensure() expected actionable activation gate error")
	}
	for _, want := range []string{"activation", "403"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want to contain %q", err.Error(), want)
		}
	}
	assertEmptyDir(t, tempBase)
}

func TestEnsureUnreadableRemoteCacheIsReplacedAfterPreparation(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission checks require an ordinary user")
	}
	upstream := filepath.Join(t.TempDir(), "mihomo")
	provider := loadTestProvider(t, `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
    x-mio:
      import:
        hosts: merge
`)
	realPath := filepath.Join(upstream, "proxy_providers", "work.yaml")
	writeTestCache(t, realPath, "hosts:\n  old: 1\n", 0)
	if err := os.Chmod(realPath, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(realPath, 0o600) })

	prepared := "hosts:\n  remote: 2\nproxies: []\n"
	m, tempBase := testManager(t, upstream)
	m.processFor = func(home string) processAdapter {
		fake := &fakeProcess{}
		fake.launchFn = func(_ context.Context, runtimePath string) (mihomo.Instance, error) {
			cachePath := filepath.Join(home, "proxy_providers", "provider.yaml")
			if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err != nil {
				return mihomo.Instance{}, err
			}
			if err := os.WriteFile(cachePath, []byte(prepared), 0o600); err != nil {
				return mihomo.Instance{}, err
			}
			return mihomo.Instance{PID: 4242, StartToken: "token", Executable: "/fake", Arguments: []string{"-f", runtimePath}, UID: os.Getuid()}, nil
		}
		return fake
	}
	m.waitReady = func(context.Context, readyRequest) error { return nil }

	snapshot, err := m.Ensure(context.Background(), provider)
	if err != nil {
		t.Fatalf("Ensure() error = %v", err)
	}
	if !snapshot.Prepared || !snapshot.Exists || snapshot.Node == nil {
		t.Fatalf("snapshot = %#v", snapshot)
	}
	got, err := os.ReadFile(realPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != prepared {
		t.Errorf("cache = %q, want %q", got, prepared)
	}
	assertEmptyDir(t, tempBase)
}

func TestPrepareRejectsUnreadablePreparedCache(t *testing.T) {
	upstream := filepath.Join(t.TempDir(), "mihomo")
	provider := loadTestProvider(t, `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
    x-mio:
      import:
        hosts: merge
`)
	realPath := filepath.Join(upstream, "proxy_providers", "work.yaml")
	m, tempBase := testManager(t, upstream)
	m.processFor = func(home string) processAdapter {
		fake := &fakeProcess{}
		fake.launchFn = func(_ context.Context, runtimePath string) (mihomo.Instance, error) {
			cachePath := filepath.Join(home, "proxy_providers", "provider.yaml")
			if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err != nil {
				return mihomo.Instance{}, err
			}
			if err := os.WriteFile(cachePath, []byte("hosts:\n  remote: 2\n"), 0o200); err != nil {
				return mihomo.Instance{}, err
			}
			return mihomo.Instance{PID: 4242, StartToken: "token", Executable: "/fake", Arguments: []string{"-f", runtimePath}, UID: os.Getuid()}, nil
		}
		return fake
	}
	m.waitReady = func(context.Context, readyRequest) error { return nil }

	_, err := m.Ensure(context.Background(), provider)
	if err == nil {
		t.Fatal("Ensure() expected unreadable prepared cache error")
	}
	if !strings.Contains(err.Error(), "readable") {
		t.Errorf("error = %q, want to contain %q", err.Error(), "readable")
	}
	if _, statErr := os.Stat(realPath); !os.IsNotExist(statErr) {
		t.Errorf("unreadable prepared cache was installed: %v", statErr)
	}
	assertEmptyDir(t, tempBase)
}

func TestPrepareTimeoutStopsIsolatedProcessAndCleansUp(t *testing.T) {
	upstream := filepath.Join(t.TempDir(), "mihomo")
	provider := loadTestProvider(t, `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
`)
	m, tempBase := testManager(t, upstream)
	m.Timeout = 100 * time.Millisecond
	var fake *fakeProcess
	m.processFor = func(home string) processAdapter {
		fake = &fakeProcess{}
		return fake
	}
	m.waitReady = func(ctx context.Context, req readyRequest) error {
		<-ctx.Done()
		return ctx.Err()
	}
	_, err := m.Ensure(context.Background(), provider)
	if err == nil {
		t.Fatal("Ensure() expected timeout error")
	}
	for _, want := range []string{"timed out", "hosts", "required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want to contain %q", err.Error(), want)
		}
	}
	if fake == nil {
		t.Fatal("preparation process was not created")
	}
	if _, _, stopCalls := fake.calls(); stopCalls != 1 {
		t.Errorf("stop calls = %d, want 1", stopCalls)
	}
	if _, statErr := os.Stat(filepath.Join(upstream, "proxy_providers", "work.yaml")); !os.IsNotExist(statErr) {
		t.Errorf("timeout created cache: %v", statErr)
	}
	assertEmptyDir(t, tempBase)
}

func TestPrepareTimeoutKillsRealStubProcessAndCleansUp(t *testing.T) {
	upstream := filepath.Join(t.TempDir(), "mihomo")
	provider := loadTestProvider(t, `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
`)
	root := t.TempDir()
	pidFile := filepath.Join(root, "pid")
	binary := filepath.Join(root, "stub-mihomo")
	script := "#!/bin/sh\nif [ \"$1\" = \"-t\" ]; then exit 0; fi\necho $$ > \"" + pidFile + "\"\ntrap 'exit 0' TERM\nwhile true; do sleep 0.05; done\n"
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	m, tempBase := testManager(t, upstream)
	m.Binary = binary
	m.Timeout = 2 * time.Second
	m.waitReady = func(ctx context.Context, req readyRequest) error {
		for {
			if _, err := os.Stat(pidFile); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
		}
		<-ctx.Done()
		return ctx.Err()
	}
	_, err := m.Ensure(context.Background(), provider)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("Ensure() error = %v, want timeout error", err)
	}
	data, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Fatalf("stub process did not start: %v", readErr)
	}
	var pid int
	if _, scanErr := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); scanErr != nil {
		t.Fatalf("parse pid %q: %v", data, scanErr)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		inspectErr := syscall.Kill(pid, 0)
		if errors.Is(inspectErr, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed-out isolated process %d still alive: %v", pid, inspectErr)
		}
		time.Sleep(20 * time.Millisecond)
	}
	assertEmptyDir(t, tempBase)
}

func TestPrepareValidationFailureCleansUpTemp(t *testing.T) {
	upstream := filepath.Join(t.TempDir(), "mihomo")
	provider := loadTestProvider(t, `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
`)
	m, tempBase := testManager(t, upstream)
	var fake *fakeProcess
	m.processFor = func(home string) processAdapter {
		fake = &fakeProcess{validateFn: func(context.Context, string) error { return errors.New("bad isolated config") }}
		return fake
	}
	_, err := m.Ensure(context.Background(), provider)
	if err == nil || !strings.Contains(err.Error(), "bad isolated config") {
		t.Fatalf("Ensure() error = %v, want validation failure", err)
	}
	if fake == nil {
		t.Fatal("validation process was not created")
	}
	if _, launchCalls, stopCalls := fake.calls(); launchCalls != 0 || stopCalls != 0 {
		t.Errorf("calls launch=%d stop=%d, want 0/0", launchCalls, stopCalls)
	}
	assertEmptyDir(t, tempBase)
}

func TestEnsureWithRealMihomoPreservesHeadersAndRawCache(t *testing.T) {
	binary, err := exec.LookPath("mihomo")
	if err != nil {
		t.Skip("mihomo binary is not available")
	}
	var headerCalls int
	var missingHeaders bool
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headerCalls++
		if r.Header.Get("User-Agent") != "clash.meta" || r.Header.Get("X-Phase0-Token") != "synthetic-token" {
			missingHeaders = true
		}
		mu.Unlock()
		switch r.URL.Path {
		case "/work":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/final":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = io.WriteString(w, "proxies:\n  - name: node\n    type: ss\n    server: 127.0.0.1\n    port: 443\n    cipher: aes-128-gcm\n    password: synthetic\nhosts:\n  remote.example: 10.0.0.2\ndns:\n  nameserver: [8.8.8.8]\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	upstream := filepath.Join(t.TempDir(), "mihomo")
	providersPath := filepath.Join(t.TempDir(), "providers.yaml")
	providersYAML := fmt.Sprintf(`
proxy-providers:
  work:
    type: http
    url: %s/work?token=SYNTHETIC-URL-TOKEN
    path: ./proxy_providers/work.yaml
    interval: 3600
    header:
      User-Agent: [clash.meta]
      X-Phase0-Token: [synthetic-token]
    x-mio:
      import:
        hosts: merge
`, server.URL)
	if err := os.WriteFile(providersPath, []byte(providersYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := config.LoadProviders(providersPath)
	if err != nil {
		t.Fatal(err)
	}
	provider := catalog.Providers[0]

	m := NewManager(binary, upstream, 5*time.Second)
	snapshot, err := m.Ensure(context.Background(), provider)
	if err != nil {
		t.Fatalf("Ensure() error = %v", err)
	}
	if !snapshot.Prepared || !snapshot.Exists || snapshot.Node == nil {
		t.Fatalf("snapshot = %#v", snapshot)
	}
	mu.Lock()
	calls := headerCalls
	missing := missingHeaders
	mu.Unlock()
	if calls < 2 || missing {
		t.Errorf("server calls = %d missingHeaders = %v, want headers on redirect fetch", calls, missing)
	}
	cachePath := filepath.Join(upstream, "proxy_providers", "work.yaml")
	data, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"proxies:", "hosts:", "remote.example", "dns:", "8.8.8.8"} {
		if !strings.Contains(text, want) {
			t.Errorf("raw cache missing %q:\n%s", want, text)
		}
	}
	if nodeValue(snapshot.Node, "hosts", "remote.example") != "10.0.0.2" {
		t.Errorf("snapshot missing imported hosts field")
	}
}

func TestEnsureRealMihomoActivationGatePreservesWarmCache(t *testing.T) {
	binary, err := exec.LookPath("mihomo")
	if err != nil {
		t.Skip("mihomo binary is not available")
	}
	var calls int
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	upstream := filepath.Join(t.TempDir(), "mihomo")
	providersPath := filepath.Join(t.TempDir(), "providers.yaml")
	providersYAML := fmt.Sprintf(`
proxy-providers:
  work:
    type: http
    url: %s/work
    path: ./proxy_providers/work.yaml
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
`, server.URL)
	if err := os.WriteFile(providersPath, []byte(providersYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := config.LoadProviders(providersPath)
	if err != nil {
		t.Fatal(err)
	}
	provider := catalog.Providers[0]

	m := NewManager(binary, upstream, 5*time.Second)
	start := time.Now()
	_, err = m.Ensure(context.Background(), provider)
	if err == nil {
		t.Fatal("Ensure() expected activation gate failure")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("gated preparation took %v, want early bounded failure", elapsed)
	}
	for _, want := range []string{"activation", "403", "hosts", "required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want to contain %q", err.Error(), want)
		}
	}
	if _, statErr := os.Stat(filepath.Join(upstream, "proxy_providers", "work.yaml")); !os.IsNotExist(statErr) {
		t.Errorf("gated preparation created cache: %v", statErr)
	}
	mu.Lock()
	callCount := calls
	mu.Unlock()
	if callCount > 2 {
		t.Errorf("gated provider requests = %d, want no retry loop", callCount)
	}

	// A warm cache is reused immediately and never hits the gated URL.
	warm := "proxies:\n  - name: node\nhosts:\n  remote.example: 10.0.0.2\n"
	cachePath := filepath.Join(upstream, "proxy_providers", "work.yaml")
	writeTestCache(t, cachePath, warm, 3*time.Hour)
	mu.Lock()
	calls = 0
	mu.Unlock()
	snapshot, err := m.Ensure(context.Background(), provider)
	if err != nil {
		t.Fatalf("Ensure(warm) error = %v", err)
	}
	if !snapshot.Exists || snapshot.Prepared {
		t.Errorf("warm snapshot = %#v, want reused", snapshot)
	}
	mu.Lock()
	callCount = calls
	mu.Unlock()
	if callCount != 0 {
		t.Errorf("warm cache triggered %d network requests, want 0", callCount)
	}
	got, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != warm {
		t.Errorf("warm cache changed to %q", got)
	}
}

func mappingNode(node *yaml.Node, key string) *yaml.Node {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.DocumentNode && len(node.Content) == 1 {
		node = node.Content[0]
	}
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func nodeValue(node *yaml.Node, path ...string) string {
	current := node
	for _, segment := range path {
		current = mappingNode(current, segment)
		if current == nil {
			return ""
		}
	}
	if current.Kind == yaml.ScalarNode {
		return current.Value
	}
	if current.Kind == yaml.SequenceNode && len(current.Content) > 0 {
		return current.Content[0].Value
	}
	return ""
}
