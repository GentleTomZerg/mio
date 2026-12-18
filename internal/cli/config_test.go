package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const configBaseFixture = `
mixed-port: 7890
proxy-providers: {}
unknown-base:
  keep: me
hosts:
  local.example: 10.0.0.1
  collision.example: 10.0.0.9
dns:
  enable: true
  listen: "127.0.0.1:7874"
  nameserver: [1.1.1.1]
  proxy-server-nameserver: ["udp://127.0.0.1:7874"]
  nameserver-policy:
    "+.example.com": 100.100.100.100
  fake-ip-filter: ["+.lan", "+.local"]
  secret-field: "BASE-SECRET-VALUE"
`

const configProvidersFixture = `
proxy-providers:
  work:
    type: http
    url: https://user:URL-SECRET@example.invalid/api/v1/sub?token=TOKEN-SECRET
    path: ./proxy_providers/work.yaml
    interval: 3600
    header:
      Authorization: ["Bearer HEADER-SECRET"]
      User-Agent: ["clash.meta"]
    filter: "(?i)work"
    upstream-extra:
      keep: true
    x-mio:
      import:
        hosts: merge
        dns.nameserver: replace
        dns.fake-ip-filter: merge
        'dns.nameserver-policy.+\.example\.com': replace
        dns.proxy-server-nameserver: merge
        sniffer: merge
  travel:
    type: file
    path: ./proxy_providers/travel.yaml
  required:
    type: file
    path: ./proxy_providers/required.yaml
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
`

const configCacheFixture = `
hosts:
  local.example: 10.0.0.1
  collision.example: 10.0.0.3
  remote.example: 10.0.0.2
dns:
  nameserver: [8.8.8.8]
  proxy-server-nameserver:
    conflict: true
  nameserver-policy:
    "+.example.com": 1.1.1.1
  fake-ip-filter: ["+.local", "+.work"]
proxy-secret:
  token: "CACHE-SECRET-VALUE"
  url: "https://cache.secret/TOKEN"
`

type configFixture struct {
	root      string
	home      string
	configDir string
	stateDir  string
	cwd       string
	cachePath string
	env       map[string]string
}

func newConfigFixture(t *testing.T, base, providers, mio, cache string) configFixture {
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
	if err := os.WriteFile(filepath.Join(configDir, "base.yaml"), []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "providers.yaml"), []byte(providers), 0o600); err != nil {
		t.Fatal(err)
	}
	if mio != "" {
		if err := os.WriteFile(filepath.Join(configDir, "mio.yaml"), []byte(mio), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cachePath := filepath.Join(home, ".config", "mihomo", "proxy_providers", "work.yaml")
	if cache != "" {
		if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cachePath, []byte(cache), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return configFixture{
		root:      root,
		home:      home,
		configDir: configDir,
		stateDir:  stateDir,
		cwd:       cwd,
		cachePath: cachePath,
		env:       map[string]string{"MIO_STATE_DIR": stateDir},
	}
}

func (f configFixture) run(t *testing.T, args ...string) runResult {
	t.Helper()
	full := append([]string{"--config-dir", f.configDir}, args...)
	return runCLI(t, full, f.env, f.home, f.cwd, "test")
}

func (f configFixture) writeState(t *testing.T, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.stateDir, "state.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func setCacheAge(t *testing.T, path string, age time.Duration) {
	t.Helper()
	mtime := time.Now().Add(-age)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestConfigExplainShowsProvenanceOutcomesAndNoSecrets(t *testing.T) {
	f := newConfigFixture(t, configBaseFixture, configProvidersFixture, "", configCacheFixture)
	setCacheAge(t, f.cachePath, 90*time.Second)

	human := f.run(t, "config", "explain", "--provider", "work")
	if human.code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout=%q stderr=%q", human.code, human.stdout, human.stderr)
	}
	if human.stderr != "" {
		t.Errorf("stderr = %q, want empty", human.stderr)
	}
	for _, want := range []string{
		"Provider: work",
		"Cache: 1m30s (" + f.cachePath + ")",
		"Rules:",
		"hosts [merge, required=false] merged",
		"dns.nameserver [replace, required=false] replaced",
		"dns.proxy-server-nameserver [merge, required=false] conflict",
		"sniffer [merge, required=false] skipped",
		"Summary: additions=2 duplicates=2 collisions=1 skips=1 warnings=0 conflicts=1 failures=0",
		"Required failures: none",
	} {
		if !strings.Contains(human.stdout, want) {
			t.Errorf("human stdout = %q, want to contain %q", human.stdout, want)
		}
	}
	assertNoConfigSecrets(t, human.stdout)
	assertNoConfigSecrets(t, human.stderr)

	jsonRes := f.run(t, "config", "explain", "--provider", "work", "--json")
	if jsonRes.code != 0 {
		t.Fatalf("json exit code = %d; stderr=%q", jsonRes.code, jsonRes.stderr)
	}
	assertNoConfigSecrets(t, jsonRes.stdout)
	var view explainView
	if err := json.Unmarshal([]byte(jsonRes.stdout), &view); err != nil {
		t.Fatalf("unmarshal explain JSON: %v\n%s", err, jsonRes.stdout)
	}
	if view.Provider != "work" {
		t.Errorf("Provider = %q, want work", view.Provider)
	}
	if !view.Cache.Exists || view.Cache.Path != f.cachePath || view.Cache.AgeSeconds == nil {
		t.Errorf("Cache = %#v", view.Cache)
	}
	if *view.Cache.AgeSeconds < 85 || *view.Cache.AgeSeconds > 95 {
		t.Errorf("AgeSeconds = %d, want about 90", *view.Cache.AgeSeconds)
	}
	if len(view.Rules) != 6 {
		t.Fatalf("Rules = %#v, want 6", view.Rules)
	}
	if view.Rules[0].Path != "hosts" || view.Rules[0].Mode != "merge" || view.Rules[0].Outcome != "merged" {
		t.Errorf("rule[0] = %#v", view.Rules[0])
	}
	if view.Rules[0].Additions != 1 || view.Rules[0].Duplicates != 1 || view.Rules[0].Collisions != 1 {
		t.Errorf("rule[0] counts = %#v", view.Rules[0])
	}
	if view.Rules[1].Outcome != "replaced" || view.Rules[1].Mode != "replace" {
		t.Errorf("rule[1] = %#v", view.Rules[1])
	}
	if view.Rules[4].Outcome != "conflict" || len(view.Rules[4].Conflicts) != 1 || view.Rules[4].Conflicts[0] != "dns.proxy-server-nameserver" {
		t.Errorf("rule[4] = %#v", view.Rules[4])
	}
	if view.Rules[5].Outcome != "skipped" || view.Rules[5].Reason != "source value is missing" {
		t.Errorf("rule[5] = %#v", view.Rules[5])
	}
	if view.Rules[0].Conflicts == nil || view.RequiredFailures == nil {
		t.Errorf("JSON slices should be stable empty arrays, not null: %#v %#v", view.Rules[0].Conflicts, view.RequiredFailures)
	}
	wantSummary := explainSummaryView{Additions: 2, Duplicates: 2, Collisions: 1, Skips: 1, Warnings: 0, Conflicts: 1, Failures: 0}
	if view.Summary != wantSummary {
		t.Errorf("Summary = %#v, want %#v", view.Summary, wantSummary)
	}
}

func assertNoConfigSecrets(t *testing.T, text string) {
	t.Helper()
	for _, secret := range []string{
		"BASE-SECRET-VALUE",
		"URL-SECRET",
		"TOKEN-SECRET",
		"HEADER-SECRET",
		"CACHE-SECRET-VALUE",
		"cache.secret",
		"10.0.0.2",
		"10.0.0.3",
		"10.0.0.9",
		"8.8.8.8",
		"1.1.1.1",
		"100.100.100.100",
		"conflict: true",
	} {
		if strings.Contains(text, secret) {
			t.Errorf("output leaked value %q: %q", secret, text)
		}
	}
}

func TestConfigExplainRequiredFailureReportsAndExitsOne(t *testing.T) {
	f := newConfigFixture(t, configBaseFixture, configProvidersFixture, "", configCacheFixture)

	human := f.run(t, "config", "explain", "--provider", "required")
	if human.code != 1 {
		t.Fatalf("exit code = %d, want 1; stdout=%q stderr=%q", human.code, human.stdout, human.stderr)
	}
	for _, want := range []string{"Provider: required", "hosts [merge, required=true] failed", "Required failures: hosts", "failures=1"} {
		if !strings.Contains(human.stdout, want) {
			t.Errorf("human stdout = %q, want to contain %q", human.stdout, want)
		}
	}
	for _, want := range []string{"hosts", "required", "missing"} {
		if !strings.Contains(human.stderr, want) {
			t.Errorf("human stderr = %q, want to contain %q", human.stderr, want)
		}
	}
	assertNoConfigSecrets(t, human.stdout+human.stderr)

	jsonRes := f.run(t, "config", "explain", "--provider", "required", "--json")
	if jsonRes.code != 1 {
		t.Fatalf("json exit code = %d, want 1; stdout=%q stderr=%q", jsonRes.code, jsonRes.stdout, jsonRes.stderr)
	}
	var view explainView
	if err := json.Unmarshal([]byte(jsonRes.stdout), &view); err != nil {
		t.Fatalf("unmarshal failure JSON: %v\n%s", err, jsonRes.stdout)
	}
	if len(view.Rules) != 1 || !view.Rules[0].Failed || view.Rules[0].Outcome != "failed" {
		t.Errorf("Rules = %#v", view.Rules)
	}
	if !reflect.DeepEqual(view.RequiredFailures, []string{"hosts"}) {
		t.Errorf("RequiredFailures = %#v, want [hosts]", view.RequiredFailures)
	}
	if view.Summary.Failures != 1 {
		t.Errorf("Summary = %#v, want 1 failure", view.Summary)
	}
	assertNoConfigSecrets(t, jsonRes.stdout+jsonRes.stderr)
}

func TestConfigBuildSummaryOfflineAndNoSideEffects(t *testing.T) {
	f := newConfigFixture(t, configBaseFixture, configProvidersFixture, "", configCacheFixture)
	setCacheAge(t, f.cachePath, 90*time.Second)
	before := captureTree(t, f.configDir, f.stateDir, f.cachePath)

	res := f.run(t, "config", "build", "--provider", "work")
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if res.stderr != "" {
		t.Errorf("stderr = %q, want empty", res.stderr)
	}
	for _, want := range []string{
		"Provider: work",
		"Cache: 1m30s (" + f.cachePath + ")",
		"Summary: additions=2 duplicates=2 collisions=1 skips=1 warnings=0 conflicts=1 failures=0",
		"Output: not written",
	} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("stdout = %q, want to contain %q", res.stdout, want)
		}
	}
	if strings.Contains(res.stdout, "proxy-providers") || strings.Contains(res.stdout, "mixed-port") {
		t.Errorf("build summary printed runtime YAML: %q", res.stdout)
	}
	assertNoConfigSecrets(t, res.stdout+res.stderr)
	if after := captureTree(t, f.configDir, f.stateDir, f.cachePath); !reflect.DeepEqual(before, after) {
		t.Errorf("config build changed files:\nbefore=%#v\nafter=%#v", before, after)
	}

	// Validate and explain are also side-effect free.
	if res := f.run(t, "config", "validate", "--provider", "work"); res.code != 0 {
		t.Fatalf("validate exit code = %d; stderr=%q", res.code, res.stderr)
	}
	if res := f.run(t, "config", "explain", "--provider", "work"); res.code != 0 {
		t.Fatalf("explain exit code = %d; stderr=%q", res.code, res.stderr)
	}
	if after := captureTree(t, f.configDir, f.stateDir, f.cachePath); !reflect.DeepEqual(before, after) {
		t.Errorf("config commands changed files:\nbefore=%#v\nafter=%#v", before, after)
	}
}

func TestConfigBuildWritesPrivateOutputOutsideManagedGenerations(t *testing.T) {
	f := newConfigFixture(t, configBaseFixture, configProvidersFixture, "", configCacheFixture)
	before := captureTree(t, f.configDir, f.stateDir, f.cachePath)

	// Relative output paths resolve from the caller's working directory.
	relOutput := filepath.Join("out", "runtime.yaml")
	absOutput := filepath.Join(f.cwd, relOutput)
	res := f.run(t, "config", "build", "--provider", "work", "--output", relOutput)
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stdout, "Output: "+absOutput+" (mode 0600, outside managed generations)") {
		t.Errorf("stdout = %q, want output summary for %s", res.stdout, absOutput)
	}
	assertNoConfigSecrets(t, res.stdout+res.stderr)

	info, err := os.Stat(absOutput)
	if err != nil {
		t.Fatalf("stat output: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("output permissions = %o, want 600", got)
	}
	dirInfo, err := os.Stat(filepath.Dir(absOutput))
	if err != nil {
		t.Fatalf("stat output dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Errorf("output dir permissions = %o, want 700", got)
	}
	runtime, err := os.ReadFile(absOutput)
	if err != nil {
		t.Fatal(err)
	}
	text := string(runtime)
	if !strings.Contains(text, "proxy-providers:") || !strings.Contains(text, "work:") {
		t.Errorf("runtime missing selected provider:\n%s", text)
	}
	if strings.Contains(text, "travel:") || strings.Contains(text, "required:") {
		t.Errorf("runtime contains unselected providers:\n%s", text)
	}
	if strings.Contains(text, "x-mio") {
		t.Errorf("runtime contains x-mio metadata:\n%s", text)
	}
	if !strings.Contains(text, "unknown-base:") || !strings.Contains(text, "keep: me") || !strings.Contains(text, "upstream-extra:") {
		t.Errorf("runtime lost unknown native fields:\n%s", text)
	}
	if !strings.Contains(text, "remote.example: 10.0.0.2") {
		t.Errorf("runtime missing merged host:\n%s", text)
	}
	if !strings.Contains(text, "URL-SECRET") || !strings.Contains(text, "BASE-SECRET-VALUE") {
		t.Errorf("runtime should carry secret-bearing values only to explicit output:\n%s", text)
	}
	if strings.Contains(text, "CACHE-SECRET-VALUE") || strings.Contains(text, "cache.secret") {
		t.Errorf("runtime imported unconfigured cache fields:\n%s", text)
	}
	if strings.Contains(res.stdout, "remote.example") || strings.Contains(res.stdout, "URL-SECRET") {
		t.Errorf("summary leaked runtime values: %q", res.stdout)
	}
	if after := captureTree(t, f.configDir, f.stateDir, f.cachePath); !reflect.DeepEqual(before, after) {
		t.Errorf("config build --output changed managed inputs:\nbefore=%#v\nafter=%#v", before, after)
	}

	// Existing permissive output is replaced with a private file.
	if err := os.Chmod(absOutput, 0o644); err != nil {
		t.Fatal(err)
	}
	res = f.run(t, "config", "build", "--provider", "work", "--output", relOutput)
	if res.code != 0 {
		t.Fatalf("overwrite exit code = %d; stderr=%q", res.code, res.stderr)
	}
	info, err = os.Stat(absOutput)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("overwritten output permissions = %o, want 600", got)
	}
}

func TestConfigBuildRejectsManagedGenerationOutput(t *testing.T) {
	f := newConfigFixture(t, configBaseFixture, configProvidersFixture, "", configCacheFixture)
	gensDir := filepath.Join(f.stateDir, "generations", "0000001")
	target := filepath.Join(gensDir, "runtime.yaml")

	res := f.run(t, "config", "build", "--provider", "work", "--output", target)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stderr, "managed generations") {
		t.Errorf("stderr = %q, want managed generations rejection", res.stderr)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("output inside managed generations was created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "generations")); !os.IsNotExist(err) {
		t.Errorf("generations directory was created: %v", err)
	}

	// Symlinked parents resolving inside managed generations are rejected too.
	if err := os.MkdirAll(filepath.Join(f.stateDir, "generations"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(f.cwd, "linked-generations")
	if err := os.Symlink(filepath.Join(f.stateDir, "generations"), link); err != nil {
		t.Fatal(err)
	}
	res = f.run(t, "config", "build", "--provider", "work", "--output", filepath.Join(link, "runtime.yaml"))
	if res.code != 1 || !strings.Contains(res.stderr, "managed generations") {
		t.Fatalf("symlink output exit=%d stderr=%q, want managed generations rejection", res.code, res.stderr)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "generations", "runtime.yaml")); !os.IsNotExist(err) {
		t.Errorf("symlinked output inside managed generations was created: %v", err)
	}
}

func TestConfigBuildRequiredFailureDoesNotWriteOutput(t *testing.T) {
	f := newConfigFixture(t, configBaseFixture, configProvidersFixture, "", configCacheFixture)
	output := filepath.Join(f.cwd, "failed", "runtime.yaml")
	res := f.run(t, "config", "build", "--provider", "required", "--output", output)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stderr, "hosts") || !strings.Contains(res.stderr, "required") {
		t.Errorf("stderr = %q, want missing required hosts", res.stderr)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Errorf("failed build wrote output: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(output)); !os.IsNotExist(err) {
		t.Errorf("failed build created output directory: %v", err)
	}
}

func TestConfigValidateDescribesChecksAndWarnings(t *testing.T) {
	f := newConfigFixture(t, configBaseFixture, configProvidersFixture, "", configCacheFixture)
	setCacheAge(t, f.cachePath, 90*time.Second)

	res := f.run(t, "config", "validate", "--provider", "work")
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if res.stderr != "" {
		t.Errorf("stderr = %q, want empty", res.stderr)
	}
	for _, want := range []string{
		"Checks:",
		"inputs: ok (base.yaml, providers.yaml, mio.yaml)",
		"selection: ok (work from explicit provider)",
		"import policy: ok (6 rules)",
		"cache snapshot: ok (1m30s at " + f.cachePath + ")",
		"imports: ok (additions=2 duplicates=2 collisions=1 conflicts=1 skips=1 warnings=0)",
		`assembled structure: ok (exactly one provider "work"; no private metadata)`,
	} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("stdout = %q, want to contain %q", res.stdout, want)
		}
	}
	assertNoConfigSecrets(t, res.stdout+res.stderr)

	// Missing optional cache is a warning with exit 0.
	if err := os.Remove(f.cachePath); err != nil {
		t.Fatal(err)
	}
	missing := f.run(t, "config", "validate", "--provider", "work")
	if missing.code != 0 {
		t.Fatalf("missing cache exit code = %d, want 0; stdout=%q stderr=%q", missing.code, missing.stdout, missing.stderr)
	}
	for _, want := range []string{"cache snapshot: warning", "missing at " + f.cachePath, "imports: ok", "skips=6"} {
		if !strings.Contains(missing.stdout, want) {
			t.Errorf("stdout = %q, want to contain %q", missing.stdout, want)
		}
	}
	if missing.stderr != "" {
		t.Errorf("missing optional cache stderr = %q, want empty", missing.stderr)
	}

	// Missing required import fails clearly.
	failed := f.run(t, "config", "validate", "--provider", "required")
	if failed.code != 1 {
		t.Fatalf("required failure exit code = %d, want 1; stdout=%q stderr=%q", failed.code, failed.stdout, failed.stderr)
	}
	for _, want := range []string{"inputs: ok", "selection: ok (required from explicit provider)", "imports: failed", "required failures: hosts", "assembled structure: not checked"} {
		if !strings.Contains(failed.stdout, want) {
			t.Errorf("stdout = %q, want to contain %q", failed.stdout, want)
		}
	}
	for _, want := range []string{"hosts", "required", "missing"} {
		if !strings.Contains(failed.stderr, want) {
			t.Errorf("stderr = %q, want to contain %q", failed.stderr, want)
		}
	}
	assertNoConfigSecrets(t, failed.stdout+failed.stderr)
}

func TestConfigCommandsResolveSelectionWithoutChangingIt(t *testing.T) {
	mio := "default-provider: travel\n"
	f := newConfigFixture(t, configBaseFixture, configProvidersFixture, mio, configCacheFixture)
	stateBefore := `{"version":1,"selected_provider":"work","deployment":{"provider":"travel"}}`
	f.writeState(t, stateBefore)
	before := captureTree(t, f.configDir, f.stateDir, f.cachePath)

	res := f.run(t, "config", "build")
	if res.code != 0 {
		t.Fatalf("default resolution exit code = %d; stderr=%q", res.code, res.stderr)
	}
	if !strings.Contains(res.stdout, "Provider: work") {
		t.Errorf("stdout = %q, want persisted work to win over default", res.stdout)
	}
	res = f.run(t, "config", "build", "--provider", "travel")
	if res.code != 0 {
		t.Fatalf("explicit resolution exit code = %d; stderr=%q", res.code, res.stderr)
	}
	if !strings.Contains(res.stdout, "Provider: travel") {
		t.Errorf("stdout = %q, want explicit travel", res.stdout)
	}
	if after := captureTree(t, f.configDir, f.stateDir, f.cachePath); !reflect.DeepEqual(before, after) {
		t.Errorf("config commands changed selection or files:\nbefore=%#v\nafter=%#v", before, after)
	}
	stateAfter, err := os.ReadFile(filepath.Join(f.stateDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(stateAfter) != stateBefore {
		t.Errorf("selection changed to %q, want %q", stateAfter, stateBefore)
	}
}

func TestConfigExplainRepeatedOutputsAreStable(t *testing.T) {
	f := newConfigFixture(t, configBaseFixture, configProvidersFixture, "", configCacheFixture)
	// Future mtime clamps age to zero for deterministic repeatable reports.
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(f.cachePath, future, future); err != nil {
		t.Fatal(err)
	}

	first := f.run(t, "config", "explain", "--provider", "work", "--json")
	second := f.run(t, "config", "explain", "--provider", "work", "--json")
	if first.code != 0 || second.code != 0 {
		t.Fatalf("exit codes = %d, %d; stderr=%q %q", first.code, second.code, first.stderr, second.stderr)
	}
	if first.stdout != second.stdout {
		t.Errorf("repeated JSON reports differ:\nfirst:\n%s\nsecond:\n%s", first.stdout, second.stdout)
	}
	humanFirst := f.run(t, "config", "explain", "--provider", "work")
	humanSecond := f.run(t, "config", "explain", "--provider", "work")
	if humanFirst.stdout != humanSecond.stdout {
		t.Errorf("repeated human reports differ:\nfirst:\n%s\nsecond:\n%s", humanFirst.stdout, humanSecond.stdout)
	}
}

func TestConfigCommandUsageAndHelp(t *testing.T) {
	root := t.TempDir()
	help := runCLI(t, []string{"config", "--help"}, nil, filepath.Join(root, "home"), root, "test")
	if help.code != 0 {
		t.Fatalf("help exit code = %d, want 0; stderr=%q", help.code, help.stderr)
	}
	for _, want := range []string{"build", "validate", "explain"} {
		if !strings.Contains(help.stdout, want) {
			t.Errorf("help stdout = %q, want to contain %q", help.stdout, want)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "home")); !os.IsNotExist(err) {
		t.Errorf("config help created home directory: %v", err)
	}

	usageCases := [][]string{
		{"config", "build", "extra"},
		{"config", "validate", "extra"},
		{"config", "explain", "extra"},
		{"config", "explain", "--bogus"},
		{"config", "validate", "--json"},
		{"config", "build", "--output"},
		{"config", "build", "--output", ""},
		{"config", "build", "--provider"},
	}
	for _, args := range usageCases {
		res := runCLI(t, args, nil, filepath.Join(root, "home"), root, "test")
		if res.code != 2 {
			t.Errorf("args %v exit code = %d, want 2; stdout=%q stderr=%q", args, res.code, res.stdout, res.stderr)
		}
	}
}

func TestConfigReportGoldenFiles(t *testing.T) {
	f := newConfigFixture(t, configBaseFixture, configProvidersFixture, "", configCacheFixture)
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(f.cachePath, future, future); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		args []string
		file string
	}{
		{name: "explain human", args: []string{"config", "explain", "--provider", "work"}, file: "explain_work.golden"},
		{name: "explain json", args: []string{"config", "explain", "--provider", "work", "--json"}, file: "explain_work.json.golden"},
		{name: "validate human", args: []string{"config", "validate", "--provider", "work"}, file: "validate_work.golden"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := f.run(t, tt.args...)
			if res.code != 0 {
				t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, res.stderr)
			}
			if res.stderr != "" {
				t.Errorf("stderr = %q, want empty", res.stderr)
			}
			normalized := strings.ReplaceAll(res.stdout, f.cachePath, "<CACHE_PATH>")
			path := filepath.Join("testdata", tt.file)
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden %s: %v", path, err)
			}
			if normalized != string(want) {
				t.Errorf("output mismatch:\ngot:\n%s\nwant:\n%s", normalized, want)
			}
		})
	}
}

func TestConfigValidateMalformedBaseReportsInputFailure(t *testing.T) {
	f := newConfigFixture(t, "- not-a-mapping\n", configProvidersFixture, "", configCacheFixture)
	res := f.run(t, "config", "validate", "--provider", "work")
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	for _, want := range []string{"Checks:", "inputs: failed", "base document must be a mapping", "imports: not checked (inputs failed)", "assembled structure: not checked (inputs failed)"} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("stdout = %q, want to contain %q", res.stdout, want)
		}
	}
}

type treeEntry struct {
	mode    os.FileMode
	content []byte
	modTime time.Time
	isDir   bool
}

func captureTree(t *testing.T, paths ...string) map[string]treeEntry {
	t.Helper()
	result := make(map[string]treeEntry)
	for _, root := range paths {
		info, err := os.Stat(root)
		if err != nil {
			if os.IsNotExist(err) {
				result[root] = treeEntry{}
				continue
			}
			t.Fatal(err)
		}
		if !info.IsDir() {
			data, err := os.ReadFile(root)
			if err != nil {
				t.Fatal(err)
			}
			result[root] = treeEntry{mode: info.Mode().Perm(), content: data, modTime: info.ModTime()}
			continue
		}
		err = filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			entry := treeEntry{mode: info.Mode().Perm(), isDir: info.IsDir(), modTime: info.ModTime()}
			if !info.IsDir() {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				entry.content = data
			}
			result[path] = entry
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return result
}
