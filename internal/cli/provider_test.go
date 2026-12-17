package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type providerFixture struct {
	root      string
	home      string
	configDir string
	stateDir  string
	cwd       string
	env       map[string]string
}

func newProviderFixture(t *testing.T, providersYAML, mioYAML string) providerFixture {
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
	if err := os.WriteFile(filepath.Join(configDir, "providers.yaml"), []byte(providersYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if mioYAML != "" {
		if err := os.WriteFile(filepath.Join(configDir, "mio.yaml"), []byte(mioYAML), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return providerFixture{
		root:      root,
		home:      home,
		configDir: configDir,
		stateDir:  stateDir,
		cwd:       cwd,
		env:       map[string]string{"MIO_STATE_DIR": stateDir},
	}
}

func (f providerFixture) writeState(t *testing.T, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.stateDir, "state.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f providerFixture) run(t *testing.T, args ...string) runResult {
	t.Helper()
	full := append([]string{"--config-dir", f.configDir}, args...)
	return runCLI(t, full, f.env, f.home, f.cwd, "test")
}

const providerSecretsFixture = `
proxy-providers:
  work:
    type: http
    url: https://user:SECRET-PASSWORD@example.invalid/api/v1/client/subscribe?token=SECRET-TOKEN
    path: ./proxy_providers/work.yaml
    interval: 3600
    header:
      Authorization: ["Bearer SECRET-HEADER-TOKEN"]
      User-Agent: ["clash.meta"]
    health-check:
      enable: true
      interval: 300
      url: https://www.gstatic.com/generate_204
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
        'dns.nameserver-policy.+\.example\.com': replace
  travel:
    type: file
    path: ./proxy_providers/travel.yaml
`

func TestProviderListShowsSelectionDeploymentAndCache(t *testing.T) {
	f := newProviderFixture(t, providerSecretsFixture, "")
	f.writeState(t, `{
  "version": 1,
  "selected_provider": "work",
  "deployment": {"provider": "travel", "generation": "0000042"}
}`)

	res := f.run(t, "provider", "list")
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, res.stderr)
	}
	if res.stderr != "" {
		t.Errorf("stderr = %q, want empty", res.stderr)
	}
	for _, want := range []string{"NAME", "TYPE", "SELECTED", "DEPLOYED", "CACHE", "work", "travel", "yes", "no", "absent"} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("stdout = %q, want to contain %q", res.stdout, want)
		}
	}
	if strings.Contains(res.stdout, "SECRET") || strings.Contains(res.stdout, "Bearer") {
		t.Errorf("stdout leaked secret: %q", res.stdout)
	}

	jsonRes := f.run(t, "provider", "list", "--json")
	if jsonRes.code != 0 {
		t.Fatalf("json exit code = %d, want 0; stderr=%q", jsonRes.code, jsonRes.stderr)
	}
	var view providerListView
	if err := json.Unmarshal([]byte(jsonRes.stdout), &view); err != nil {
		t.Fatalf("unmarshal list JSON: %v\n%s", err, jsonRes.stdout)
	}
	if view.SelectedProvider == nil || *view.SelectedProvider != "work" {
		t.Errorf("SelectedProvider = %v, want work", view.SelectedProvider)
	}
	if view.DeployedProvider == nil || *view.DeployedProvider != "travel" {
		t.Errorf("DeployedProvider = %v, want travel", view.DeployedProvider)
	}
	if len(view.Providers) != 2 {
		t.Fatalf("Providers = %#v, want 2", view.Providers)
	}
	if view.Providers[0].Name != "travel" || view.Providers[1].Name != "work" {
		t.Errorf("providers not sorted: %#v", view.Providers)
	}
	if !view.Providers[1].Selected || view.Providers[1].Deployed {
		t.Errorf("work flags = selected:%v deployed:%v", view.Providers[1].Selected, view.Providers[1].Deployed)
	}
	if view.Providers[0].Selected || !view.Providers[0].Deployed {
		t.Errorf("travel flags = selected:%v deployed:%v", view.Providers[0].Selected, view.Providers[0].Deployed)
	}
	wantCachePath := filepath.Join(f.home, ".config", "mihomo", "proxy_providers", "work.yaml")
	if view.Providers[1].Cache.Path != wantCachePath {
		t.Errorf("work cache path = %q, want %q", view.Providers[1].Cache.Path, wantCachePath)
	}
	if view.Providers[1].Cache.Exists {
		t.Error("work cache Exists = true, want false")
	}
	if view.Providers[1].Cache.AgeSeconds != nil {
		t.Errorf("work cache AgeSeconds = %v, want nil", *view.Providers[1].Cache.AgeSeconds)
	}
}

func TestProviderListCacheAgeAndCustomHome(t *testing.T) {
	mio := "mihomo:\n  home: ~/custom-mihomo\n"
	f := newProviderFixture(t, providerSecretsFixture, mio)
	cachePath := filepath.Join(f.home, "custom-mihomo", "proxy_providers", "work.yaml")
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, []byte("proxies: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mtime := time.Now().Add(-90 * time.Second)
	if err := os.Chtimes(cachePath, mtime, mtime); err != nil {
		t.Fatal(err)
	}

	res := f.run(t, "provider", "list", "--json")
	if res.code != 0 {
		t.Fatalf("exit code = %d; stderr=%q", res.code, res.stderr)
	}
	var view providerListView
	if err := json.Unmarshal([]byte(res.stdout), &view); err != nil {
		t.Fatal(err)
	}
	work := view.Providers[1]
	if !work.Cache.Exists || work.Cache.AgeSeconds == nil {
		t.Fatalf("work cache = %#v, want present with age", work.Cache)
	}
	if *work.Cache.AgeSeconds < 85 || *work.Cache.AgeSeconds > 95 {
		t.Errorf("age = %d, want about 90", *work.Cache.AgeSeconds)
	}
	if work.Cache.Path != cachePath {
		t.Errorf("cache path = %q, want %q", work.Cache.Path, cachePath)
	}

	human := f.run(t, "provider", "list")
	if human.code != 0 {
		t.Fatalf("human exit code = %d; stderr=%q", human.code, human.stderr)
	}
	if !strings.Contains(human.stdout, "1m30s") {
		t.Errorf("human stdout = %q, want age 1m30s", human.stdout)
	}
}

func TestProviderCurrentResolutionPrecedence(t *testing.T) {
	providersYAML := `
proxy-providers:
  work:
    type: http
    path: ./proxy_providers/work.yaml
  travel:
    type: http
    path: ./proxy_providers/travel.yaml
`
	t.Run("ambiguous without selection", func(t *testing.T) {
		f := newProviderFixture(t, providersYAML, "")
		res := f.run(t, "provider", "current")
		if res.code != 1 {
			t.Fatalf("exit code = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		for _, want := range []string{"travel, work", "mio provider switch NAME"} {
			if !strings.Contains(res.stderr, want) {
				t.Errorf("stderr = %q, want to contain %q", res.stderr, want)
			}
		}
	})

	t.Run("default provider", func(t *testing.T) {
		f := newProviderFixture(t, providersYAML, "default-provider: travel\n")
		res := f.run(t, "provider", "current")
		if res.code != 0 {
			t.Fatalf("exit code = %d; stderr=%q", res.code, res.stderr)
		}
		if !strings.Contains(res.stdout, "travel") {
			t.Errorf("stdout = %q, want travel", res.stdout)
		}
		jsonRes := f.run(t, "provider", "current", "--json")
		var view providerCurrentView
		if err := json.Unmarshal([]byte(jsonRes.stdout), &view); err != nil {
			t.Fatal(err)
		}
		if view.SelectedProvider != "travel" || view.Source != sourceDefault {
			t.Errorf("view = %#v", view)
		}
	})

	t.Run("persisted selection overrides default and deployment", func(t *testing.T) {
		f := newProviderFixture(t, providersYAML, "default-provider: travel\n")
		f.writeState(t, `{
  "version": 1,
  "selected_provider": "work",
  "deployment": {"provider": "travel", "generation": "0000042"}
}`)
		res := f.run(t, "provider", "current", "--json")
		if res.code != 0 {
			t.Fatalf("exit code = %d; stderr=%q", res.code, res.stderr)
		}
		var view providerCurrentView
		if err := json.Unmarshal([]byte(res.stdout), &view); err != nil {
			t.Fatal(err)
		}
		if view.SelectedProvider != "work" || view.Source != sourcePersisted {
			t.Errorf("view = %#v, want work from persisted selection", view)
		}
	})

	t.Run("sole provider", func(t *testing.T) {
		f := newProviderFixture(t, "proxy-providers:\n  only:\n    type: file\n", "")
		res := f.run(t, "provider", "current", "--json")
		if res.code != 0 {
			t.Fatalf("exit code = %d; stderr=%q", res.code, res.stderr)
		}
		var view providerCurrentView
		if err := json.Unmarshal([]byte(res.stdout), &view); err != nil {
			t.Fatal(err)
		}
		if view.SelectedProvider != "only" || view.Source != sourceSole {
			t.Errorf("view = %#v, want only from sole provider", view)
		}
	})

	t.Run("stale persisted selection does not fall through", func(t *testing.T) {
		f := newProviderFixture(t, providersYAML, "default-provider: travel\n")
		f.writeState(t, `{"version":1,"selected_provider":"ghost"}`)
		res := f.run(t, "provider", "current")
		if res.code != 1 {
			t.Fatalf("exit code = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		if !strings.Contains(res.stderr, "ghost") || !strings.Contains(res.stderr, "does not exist") {
			t.Errorf("stderr = %q, want missing ghost error", res.stderr)
		}
		if strings.Contains(res.stdout, "travel") {
			t.Errorf("stdout = %q, unexpectedly fell through to default", res.stdout)
		}
	})

	t.Run("stale default provider does not fall through to sole", func(t *testing.T) {
		f := newProviderFixture(t, "proxy-providers:\n  only:\n    type: file\n", "default-provider: ghost\n")
		res := f.run(t, "provider", "current")
		if res.code != 1 {
			t.Fatalf("exit code = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		if !strings.Contains(res.stderr, "ghost") || !strings.Contains(res.stderr, "does not exist") {
			t.Errorf("stderr = %q, want missing ghost error", res.stderr)
		}
	})

	t.Run("empty catalog directs to providers.yaml", func(t *testing.T) {
		f := newProviderFixture(t, "proxy-providers: {}\n", "")
		res := f.run(t, "provider", "current")
		if res.code != 1 {
			t.Fatalf("exit code = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		if !strings.Contains(res.stderr, "providers.yaml") {
			t.Errorf("stderr = %q, want providers.yaml guidance", res.stderr)
		}
	})
}

const (
	sourceDefault   = "default_provider"
	sourcePersisted = "persisted_selection"
	sourceSole      = "sole_provider"
)

func TestProviderShowRedactsCredentialsAndDescribesPolicy(t *testing.T) {
	f := newProviderFixture(t, providerSecretsFixture, "")

	human := f.run(t, "provider", "show", "work")
	if human.code != 0 {
		t.Fatalf("exit code = %d; stderr=%q", human.code, human.stderr)
	}
	for _, want := range []string{"Name: work", "Type: http", "URL:", "Headers:", "Cache:", "Imports:", "hosts: merge (required)", `dns.nameserver-policy.+\.example\.com: replace`} {
		if !strings.Contains(human.stdout, want) {
			t.Errorf("stdout = %q, want to contain %q", human.stdout, want)
		}
	}
	for _, secret := range []string{"SECRET-PASSWORD", "SECRET-TOKEN", "SECRET-HEADER-TOKEN", "Bearer", "/api/v1/client"} {
		if strings.Contains(human.stdout, secret) || strings.Contains(human.stderr, secret) {
			t.Errorf("output leaked %q; stdout=%q stderr=%q", secret, human.stdout, human.stderr)
		}
	}
	if !strings.Contains(human.stdout, redactedValue) {
		t.Errorf("stdout = %q, want redaction marker", human.stdout)
	}
	if !strings.Contains(human.stdout, "Authorization: <redacted>") {
		t.Errorf("stdout = %q, want redacted Authorization header", human.stdout)
	}

	jsonRes := f.run(t, "provider", "show", "work", "--json")
	if jsonRes.code != 0 {
		t.Fatalf("json exit code = %d; stderr=%q", jsonRes.code, jsonRes.stderr)
	}
	for _, secret := range []string{"SECRET-PASSWORD", "SECRET-TOKEN", "SECRET-HEADER-TOKEN", "Bearer", "/api/v1/client"} {
		if strings.Contains(jsonRes.stdout, secret) {
			t.Errorf("JSON leaked %q: %s", secret, jsonRes.stdout)
		}
	}
	var view providerShowView
	if err := json.Unmarshal([]byte(jsonRes.stdout), &view); err != nil {
		t.Fatalf("unmarshal show JSON: %v\n%s", err, jsonRes.stdout)
	}
	if view.Name != "work" || view.Type != "http" {
		t.Errorf("name/type = %q/%q", view.Name, view.Type)
	}
	if !strings.Contains(view.URL, "example.invalid") || !strings.Contains(view.URL, "<redacted>") {
		t.Errorf("URL = %q, want redacted example URL", view.URL)
	}
	if len(view.Headers) != 2 || view.Headers["Authorization"] != redactedValue || view.Headers["User-Agent"] != redactedValue {
		t.Errorf("Headers = %#v", view.Headers)
	}
	if len(view.Imports) != 2 {
		t.Fatalf("Imports = %#v, want 2", view.Imports)
	}
	if view.Imports[0].Path != "hosts" || view.Imports[0].Mode != "merge" || !view.Imports[0].Required {
		t.Errorf("import[0] = %#v", view.Imports[0])
	}
	if view.Imports[1].Path != `dns.nameserver-policy.+\.example\.com` || view.Imports[1].Mode != "replace" || view.Imports[1].Required {
		t.Errorf("import[1] = %#v", view.Imports[1])
	}
}

func TestProviderShowErrorsAndUsage(t *testing.T) {
	f := newProviderFixture(t, providerSecretsFixture, "")

	res := f.run(t, "provider", "show", "ghost")
	if res.code != 1 {
		t.Fatalf("missing provider exit code = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stderr, "ghost") || !strings.Contains(res.stderr, "does not exist") {
		t.Errorf("stderr = %q", res.stderr)
	}

	for _, args := range [][]string{
		{"provider", "show"},
		{"provider", "show", "work", "extra"},
		{"provider", "show", "work", "--bogus"},
	} {
		res := f.run(t, args...)
		if res.code != 2 {
			t.Errorf("args %v exit code = %d, want 2; stderr=%q", args, res.code, res.stderr)
		}
	}
}

func TestProviderCommandsReportMalformedConfigWithLocation(t *testing.T) {
	t.Run("invalid policy", func(t *testing.T) {
		f := newProviderFixture(t, `
proxy-providers:
  work:
    type: http
    x-mio:
      import:
        'dns\q': merge
`, "")
		res := f.run(t, "provider", "list")
		if res.code != 1 {
			t.Fatalf("exit code = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		if !strings.Contains(res.stderr, "providers.yaml:7:") || !strings.Contains(res.stderr, "unknown escape") {
			t.Errorf("stderr = %q, want file location and syntax error", res.stderr)
		}
	})

	t.Run("unknown preference", func(t *testing.T) {
		f := newProviderFixture(t, providerSecretsFixture, "health:\n  typo: true\n")
		res := f.run(t, "provider", "list")
		if res.code != 1 {
			t.Fatalf("exit code = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		if !strings.Contains(res.stderr, "mio.yaml:2:") || !strings.Contains(res.stderr, "typo") {
			t.Errorf("stderr = %q, want file location and unknown setting", res.stderr)
		}
	})
}

func TestProviderHelpDoesNotLoadConfig(t *testing.T) {
	root := t.TempDir()
	res := runCLI(t, []string{"provider", "--help"}, nil, filepath.Join(root, "home"), root, "test")
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, res.stderr)
	}
	if !strings.Contains(res.stdout, "list") || !strings.Contains(res.stdout, "current") || !strings.Contains(res.stdout, "show") {
		t.Errorf("stdout missing provider subcommands: %q", res.stdout)
	}
}
