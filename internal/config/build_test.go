package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/GentleTomZerg/mio/internal/overlay"
)

func parseYAMLFixture(t *testing.T, document string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(document), &doc); err != nil {
		t.Fatalf("unmarshal fixture: %v\n%s", err, document)
	}
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) == 0 {
			return nil
		}
		return doc.Content[0]
	}
	return &doc
}

func marshalFixture(t *testing.T, node *yaml.Node) string {
	t.Helper()
	data, err := yaml.Marshal(node)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return string(data)
}

func fixtureMappingValue(node *yaml.Node, key string) *yaml.Node {
	node = resolveAliasNode(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

const buildBaseFixture = `
mixed-port: 7890
proxy-providers:
  stale:
    type: file
    path: ./stale.yaml
unknown-base:
  nested: keep-me
hosts:
  local.example: 10.0.0.1
dns:
  enable: true
  listen: "127.0.0.1:7874"
  nameserver: [1.0.0.1]
  nameserver-policy:
    "+.example.com": 100.100.100.100
  fake-ip-filter: ["+.lan", "+.local"]
rule-anchor: &ip {type: http, interval: 86400}
rule-providers:
  private_ip:
    !!merge <<: *ip
    url: https://example.invalid/private.mrs
`

const buildProvidersFixture = `
proxy-providers:
  work:
    type: http
    url: https://user:SECRET-PASSWORD@example.invalid/work?token=SECRET-TOKEN
    path: ./proxy_providers/work.yaml
    interval: 3600
    header:
      Authorization: ["Bearer SECRET-HEADER"]
      User-Agent: ["clash.meta"]
    filter: "(?i)work"
    upstream-extra:
      nested: true
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
        dns.nameserver: replace
        dns.fake-ip-filter: merge
        'dns.nameserver-policy.+\.example\.com': replace
  travel:
    type: file
    path: ./proxy_providers/travel.yaml
`

const buildSubscriptionFixture = `
hosts:
  remote.example: 10.0.0.2
dns:
  nameserver: [8.8.8.8]
  nameserver-policy:
    "+.example.com": 1.1.1.1
  fake-ip-filter: ["+.local", "+.work"]
proxies:
  - name: node
    type: ss
`

func loadBuildFixture(t *testing.T) (Provider, *yaml.Node) {
	t.Helper()
	dir := t.TempDir()
	providersPath := writeFile(t, dir, "providers.yaml", buildProvidersFixture)
	catalog, err := LoadProviders(providersPath)
	if err != nil {
		t.Fatalf("LoadProviders() error = %v", err)
	}
	work, ok := catalog.Find("work")
	if !ok {
		t.Fatal("work provider missing")
	}
	return work, parseYAMLFixture(t, buildSubscriptionFixture)
}

func TestBuildGoldenAssembly(t *testing.T) {
	provider, subscription := loadBuildFixture(t)
	base := parseYAMLFixture(t, buildBaseFixture)

	result, err := Build(BuildInput{Base: base, Subscription: subscription, Provider: provider})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	goldenPath := filepath.Join("testdata", "build_work.yaml.golden")
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden %s: %v", goldenPath, err)
	}
	if string(result.Runtime) != string(want) {
		t.Errorf("runtime mismatch:\ngot:\n%s\nwant:\n%s", result.Runtime, want)
	}

	runtimeNode := parseYAMLFixture(t, string(result.Runtime))
	if got := fixtureMappingValue(runtimeNode, "unknown-base"); got == nil || fixtureMappingValue(got, "nested").Value != "keep-me" {
		t.Errorf("unknown base field not preserved: %#v", got)
	}
	providers := fixtureMappingValue(runtimeNode, "proxy-providers")
	if providers == nil || providers.Kind != yaml.MappingNode || len(providers.Content) != 2 {
		t.Fatalf("proxy-providers = %#v, want exactly one provider", providers)
	}
	if providers.Content[0].Value != "work" {
		t.Errorf("installed provider = %q, want work", providers.Content[0].Value)
	}
	workDefinition := providers.Content[1]
	for _, field := range []string{"type", "url", "path", "interval", "header", "filter", "upstream-extra"} {
		if fixtureMappingValue(workDefinition, field) == nil {
			t.Errorf("installed work missing native field %q", field)
		}
	}
	if fixtureMappingValue(workDefinition, "x-mio") != nil {
		t.Error("installed work still has x-mio metadata")
	}
	if strings.Contains(string(result.Runtime), "x-mio") {
		t.Errorf("runtime contains private x-mio metadata:\n%s", result.Runtime)
	}
	if strings.Contains(string(result.Runtime), "stale") {
		t.Errorf("runtime still contains unselected base provider:\n%s", result.Runtime)
	}
	hosts := fixtureMappingValue(runtimeNode, "hosts")
	if fixtureMappingValue(hosts, "local.example") == nil || fixtureMappingValue(hosts, "remote.example") == nil {
		t.Errorf("hosts merge incomplete: %#v", hosts)
	}
	dns := fixtureMappingValue(runtimeNode, "dns")
	if got := fixtureMappingValue(fixtureMappingValue(dns, "nameserver"), "0"); got != nil {
		t.Errorf("unexpected helper value: %#v", got)
	}
	if n := fixtureMappingValue(dns, "nameserver"); n == nil || len(n.Content) != 1 || n.Content[0].Value != "8.8.8.8" {
		t.Errorf("nameserver replace = %#v, want [8.8.8.8]", n)
	}
	if n := fixtureMappingValue(dns, "nameserver-policy"); n == nil || fixtureMappingValue(n, "+.example.com").Value != "1.1.1.1" {
		t.Errorf("nameserver-policy replace = %#v", n)
	}
	if n := fixtureMappingValue(dns, "fake-ip-filter"); n == nil || len(n.Content) != 3 || n.Content[0].Value != "+.local" || n.Content[1].Value != "+.work" || n.Content[2].Value != "+.lan" {
		t.Errorf("fake-ip-filter merge = %#v", n)
	}
	if fixtureMappingValue(dns, "listen").Value != "127.0.0.1:7874" {
		t.Error("unrelated native dns field was not preserved")
	}
	rules := fixtureMappingValue(runtimeNode, "rule-providers")
	private := fixtureMappingValue(rules, "private_ip")
	if fixtureMappingValue(private, "type") == nil || fixtureMappingValue(private, "interval") == nil {
		t.Errorf("YAML merge key fields not preserved: %#v", private)
	}
	if len(result.Report.Changes) != 4 {
		t.Fatalf("report changes = %#v, want 4", result.Report.Changes)
	}
	if result.Report.Summary.Additions != 2 || result.Report.Summary.Duplicates != 1 || result.Report.Summary.Collisions != 0 || result.Report.Summary.Failures != 0 {
		t.Errorf("report summary = %#v", result.Report.Summary)
	}
	if err := ValidateRuntime(result.Runtime, "work"); err != nil {
		t.Errorf("ValidateRuntime() error = %v", err)
	}
}

func TestBuildStripsPrivateMetadataRecursively(t *testing.T) {
	base := parseYAMLFixture(t, `
x-mio:
  private: base
hosts:
  nested:
    x-mio: private
`)
	definition := parseYAMLFixture(t, `
type: file
path: ./local.yaml
x-mio:
  import: {}
nested:
  x-mio: private
`)
	provider := Provider{Name: "local", Definition: definition}
	beforeBase := marshalFixture(t, base)
	beforeDefinition := marshalFixture(t, definition)

	result, err := Build(BuildInput{Base: base, Provider: provider})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if strings.Contains(string(result.Runtime), "x-mio") || strings.Contains(string(result.Runtime), "private") {
		t.Errorf("runtime leaked private metadata:\n%s", result.Runtime)
	}
	if marshalFixture(t, base) != beforeBase {
		t.Error("Build mutated base input")
	}
	if marshalFixture(t, definition) != beforeDefinition {
		t.Error("Build mutated provider definition input")
	}
}

func TestBuildRequiredFailureReportsWithoutRuntime(t *testing.T) {
	// Implemented through the public Provider type once imports are constructed
	// from a provider catalog fixture.
	provider, _ := loadBuildFixture(t)
	base := parseYAMLFixture(t, "hosts:\n  local: 1\n")

	result, err := Build(BuildInput{Base: base, Subscription: nil, Provider: provider})
	if err == nil {
		t.Fatal("Build() expected required import failure")
	}
	if !strings.Contains(err.Error(), "hosts") || !strings.Contains(err.Error(), "required") {
		t.Errorf("error = %q, want missing required hosts", err)
	}
	if result.Runtime != nil {
		t.Errorf("Runtime = %q, want nil on failure", result.Runtime)
	}
	if len(result.Report.Changes) != 4 {
		t.Fatalf("partial report changes = %#v, want 4", result.Report.Changes)
	}
	if !result.Report.Changes[0].Failed || result.Report.Summary.Failures != 1 {
		t.Errorf("report = %#v", result.Report)
	}
}

func TestBuildOptionalMissingSnapshotSkipsRules(t *testing.T) {
	dir := t.TempDir()
	providersPath := writeFile(t, dir, "providers.yaml", `
proxy-providers:
  work:
    type: http
    path: ./proxy_providers/work.yaml
    x-mio:
      import:
        hosts: merge
`)
	catalog, err := LoadProviders(providersPath)
	if err != nil {
		t.Fatal(err)
	}
	work, _ := catalog.Find("work")
	base := parseYAMLFixture(t, "hosts:\n  local: 1\n")
	result, err := Build(BuildInput{Base: base, Subscription: nil, Provider: work})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if len(result.Report.Changes) != 1 || result.Report.Changes[0].Outcome != "skipped" {
		t.Errorf("report = %#v", result.Report)
	}
	if result.Report.Summary.Skips != 1 {
		t.Errorf("summary = %#v", result.Report.Summary)
	}
}

func TestBuildRejectsMalformedInputs(t *testing.T) {
	definition := parseYAMLFixture(t, "type: file\n")
	base := parseYAMLFixture(t, "hosts: {}\n")
	source := parseYAMLFixture(t, "hosts: {}\n")

	t.Run("empty provider name", func(t *testing.T) {
		_, err := Build(BuildInput{Base: base, Subscription: source, Provider: Provider{Definition: definition}})
		if err == nil || !strings.Contains(err.Error(), "name") {
			t.Fatalf("Build() error = %v", err)
		}
	})
	t.Run("provider definition not mapping", func(t *testing.T) {
		_, err := Build(BuildInput{Base: base, Provider: Provider{Name: "work", Definition: parseYAMLFixture(t, "- list\n")}})
		if err == nil || !strings.Contains(err.Error(), "definition") {
			t.Fatalf("Build() error = %v", err)
		}
	})
	t.Run("base not mapping", func(t *testing.T) {
		_, err := Build(BuildInput{Base: parseYAMLFixture(t, "- list\n"), Provider: Provider{Name: "work", Definition: definition}})
		if err == nil || !strings.Contains(err.Error(), "base") {
			t.Fatalf("Build() error = %v", err)
		}
	})
	t.Run("subscription not mapping", func(t *testing.T) {
		_, err := Build(BuildInput{Base: base, Subscription: parseYAMLFixture(t, "- list\n"), Provider: Provider{Name: "work", Definition: definition}})
		if err == nil || !strings.Contains(err.Error(), "subscription") {
			t.Fatalf("Build() error = %v", err)
		}
	})
	t.Run("duplicate base key", func(t *testing.T) {
		_, err := Build(BuildInput{Base: parseYAMLFixture(t, "dns: {}\ndns: {}\n"), Provider: Provider{Name: "work", Definition: definition}})
		if err == nil || !strings.Contains(err.Error(), "duplicate") {
			t.Fatalf("Build() error = %v", err)
		}
	})
	t.Run("reserved import rule", func(t *testing.T) {
		provider := Provider{
			Name:       "work",
			Definition: definition,
			Imports:    []overlay.Rule{{Path: []string{"x-mio"}, Mode: overlay.Merge}},
		}
		_, err := Build(BuildInput{Base: base, Provider: provider})
		if err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("Build() error = %v", err)
		}
	})
}

func TestValidateRuntimeChecksStructure(t *testing.T) {
	valid := []byte("proxy-providers:\n  work:\n    type: file\n    path: ./work.yaml\nhosts: {}\n")
	if err := ValidateRuntime(valid, "work"); err != nil {
		t.Fatalf("ValidateRuntime(valid) error = %v", err)
	}
	tests := []struct {
		name     string
		runtime  string
		provider string
		want     string
	}{
		{name: "invalid yaml", runtime: "proxy-providers: [\n", provider: "work", want: "parse"},
		{name: "not mapping", runtime: "- list\n", provider: "work", want: "mapping"},
		{name: "missing section", runtime: "hosts: {}\n", provider: "work", want: "proxy-providers"},
		{name: "empty section", runtime: "proxy-providers: {}\n", provider: "work", want: "one provider"},
		{name: "two providers", runtime: "proxy-providers:\n  work: {type: file}\n  travel: {type: file}\n", provider: "work", want: "one provider"},
		{name: "wrong provider", runtime: "proxy-providers:\n  travel: {type: file}\n", provider: "work", want: "work"},
		{name: "provider not mapping", runtime: "proxy-providers:\n  work: scalar\n", provider: "work", want: "mapping"},
		{name: "x-mio metadata", runtime: "proxy-providers:\n  work: {type: file}\nhosts:\n  nested:\n    x-mio: {}\n", provider: "work", want: "x-mio"},
		{name: "duplicate key", runtime: "proxy-providers:\n  work: {type: file}\nhosts: {}\nhosts: {}\n", provider: "work", want: "duplicate"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateRuntime([]byte(tt.runtime), tt.provider)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ValidateRuntime() error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestLoadBase(t *testing.T) {
	dir := t.TempDir()
	basePath := writeFile(t, dir, "base.yaml", "mixed-port: 7890\n")
	base, err := LoadBase(basePath)
	if err != nil {
		t.Fatalf("LoadBase() error = %v", err)
	}
	if fixtureMappingValue(base, "mixed-port").Value != "7890" {
		t.Errorf("base node = %#v", base)
	}

	if _, err := LoadBase(filepath.Join(dir, "missing.yaml")); err == nil || !strings.Contains(err.Error(), "missing.yaml") {
		t.Errorf("LoadBase(missing) error = %v", err)
	}
	badPath := writeFile(t, dir, "bad.yaml", "base: [unclosed\n")
	if _, err := LoadBase(badPath); err == nil || !strings.Contains(err.Error(), badPath) {
		t.Errorf("LoadBase(bad) error = %v", err)
	}
}
