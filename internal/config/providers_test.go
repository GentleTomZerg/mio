package config

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestLoadProvidersPreservesNativeFieldsAndParsesPolicy(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "providers.yaml", `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
    interval: 3600
    header:
      User-Agent: ["clash.meta"]
    health-check:
      enable: true
      interval: 300
      url: https://www.gstatic.com/generate_204
    filter: "(?i)work"
    upstream-extra:
      nested: true
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
        dns.nameserver: replace
        'dns.nameserver-policy.+\.example\.com': replace
  travel:
    type: file
    path: ./proxy_providers/travel.yaml
`)

	catalog, err := LoadProviders(path)
	if err != nil {
		t.Fatalf("LoadProviders() error = %v", err)
	}
	if got, want := catalog.Names(), []string{"travel", "work"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("Names() = %#v, want %#v", got, want)
	}
	work, ok := catalog.Find("work")
	if !ok {
		t.Fatal("Find(work) = false")
	}
	if work.Definition == nil {
		t.Fatal("work.Definition is nil")
	}
	for _, key := range []string{"type", "url", "path", "interval", "header", "health-check", "filter", "upstream-extra"} {
		if mappingValue(work.Definition, key) == nil {
			t.Errorf("work.Definition missing native field %q", key)
		}
	}
	if mappingValue(work.Definition, "x-mio") != nil {
		t.Error("work.Definition still contains x-mio extension")
	}
	if got := mappingValue(work.Definition, "type").Value; got != "http" {
		t.Errorf("type = %q, want http", got)
	}
	if len(work.Imports) != 3 {
		t.Fatalf("len(Imports) = %d, want 3", len(work.Imports))
	}
	if got, want := work.Imports[0].Path, []string{"hosts"}; !equalStrings(got, want) {
		t.Errorf("import[0].Path = %#v, want %#v", got, want)
	}
	if work.Imports[0].Mode != "merge" || !work.Imports[0].Required {
		t.Errorf("import[0] = %#v, want merge required", work.Imports[0])
	}
	if got, want := work.Imports[2].Path, []string{"dns", "nameserver-policy", "+.example.com"}; !equalStrings(got, want) {
		t.Errorf("import[2].Path = %#v, want %#v", got, want)
	}
	travel, ok := catalog.Find("travel")
	if !ok {
		t.Fatal("Find(travel) = false")
	}
	if len(travel.Imports) != 0 {
		t.Errorf("travel.Imports = %#v, want none", travel.Imports)
	}
}

func TestLoadProvidersEmptyCatalog(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"empty-mapping":    "proxy-providers: {}\n",
		"absent-section":   "{}\n",
		"empty-policy-map": "proxy-providers:\n  work:\n    type: http\n    url: https://example.invalid/work\n    x-mio:\n      import: {}\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeFile(t, dir, name+".yaml", content)
			catalog, err := LoadProviders(path)
			if err != nil {
				t.Fatalf("LoadProviders() error = %v", err)
			}
			if name == "empty-policy-map" {
				if len(catalog.Providers) != 1 || len(catalog.Providers[0].Imports) != 0 {
					t.Errorf("catalog = %#v, want one provider with no imports", catalog)
				}
				return
			}
			if len(catalog.Providers) != 0 {
				t.Errorf("len(Providers) = %d, want 0", len(catalog.Providers))
			}
		})
	}
}

func TestLoadProvidersRejectsMalformedInputWithLocations(t *testing.T) {
	tests := []struct {
		name     string
		document string
		want     []string
	}{
		{
			name:     "root not mapping",
			document: "- just\n- a list\n",
			want:     []string{"providers.yaml:1:", "mapping"},
		},
		{
			name:     "proxy-providers wrong kind",
			document: "proxy-providers: []\n",
			want:     []string{"providers.yaml:1:", "proxy-providers", "mapping"},
		},
		{
			name:     "unknown top-level key",
			document: "providers: {}\n",
			want:     []string{"providers.yaml:1:", "providers", "unknown"},
		},
		{
			name:     "unknown root key",
			document: "proxy-providers:\n  work:\n    type: http\n    x-mio:\n      typo: merge\n",
			want:     []string{"providers.yaml:5:", "typo", "unknown"},
		},
		{
			name:     "x-mio wrong kind",
			document: "proxy-providers:\n  work:\n    type: http\n    x-mio: []\n",
			want:     []string{"providers.yaml:4:", "x-mio", "mapping"},
		},
		{
			name:     "import wrong kind",
			document: "proxy-providers:\n  work:\n    type: http\n    x-mio:\n      import: []\n",
			want:     []string{"providers.yaml:5:", "import policy", "mapping"},
		},
		{
			name:     "invalid policy path",
			document: "proxy-providers:\n  work:\n    type: http\n    x-mio:\n      import:\n        'dns\\q': merge\n",
			want:     []string{"providers.yaml:6:", "unknown escape"},
		},
		{
			name:     "duplicate policy paths",
			document: "proxy-providers:\n  work:\n    type: http\n    x-mio:\n      import:\n        dns: merge\n        dns: replace\n",
			want:     []string{"providers.yaml:7:", "duplicate"},
		},
		{
			name:     "overlapping policy paths",
			document: "proxy-providers:\n  work:\n    type: http\n    x-mio:\n      import:\n        dns: merge\n        dns.nameserver: replace\n",
			want:     []string{"providers.yaml:7:", "overlap"},
		},
		{
			name:     "duplicate provider names",
			document: "proxy-providers:\n  work:\n    type: http\n  work:\n    type: file\n",
			want:     []string{"providers.yaml:4:", "duplicate", "work"},
		},
		{
			name:     "provider definition not mapping",
			document: "proxy-providers:\n  work: http\n",
			want:     []string{"providers.yaml:2:", "work", "mapping"},
		},
		{
			name:     "empty provider name",
			document: "proxy-providers:\n  '':\n    type: http\n",
			want:     []string{"providers.yaml:2:", "empty"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeFile(t, dir, "providers.yaml", tt.document)
			_, err := LoadProviders(path)
			if err == nil {
				t.Fatal("LoadProviders() expected an error")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want to contain %q", err.Error(), want)
				}
			}
		})
	}
}

func TestLoadProvidersMissingFileIncludesPath(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/missing.yaml"
	_, err := LoadProviders(path)
	if err == nil {
		t.Fatal("LoadProviders() expected an error")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error = %q, want path %q", err.Error(), path)
	}
}

func TestLoadProvidersParseErrorIncludesFile(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "providers.yaml", "proxy-providers: [unclosed\n")
	_, err := LoadProviders(path)
	if err == nil {
		t.Fatal("LoadProviders() expected an error")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error = %q, want path %q", err.Error(), path)
	}
}

func TestProviderAccessors(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "providers.yaml", `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
    header:
      User-Agent: [clash.meta]
      Authorization: [Bearer secret]
`)
	catalog, err := LoadProviders(path)
	if err != nil {
		t.Fatal(err)
	}
	work, _ := catalog.Find("work")
	if got := work.Type(); got != "http" {
		t.Errorf("Type() = %q, want http", got)
	}
	if got, ok := work.CachePath(); !ok || got != "./proxy_providers/work.yaml" {
		t.Errorf("CachePath() = %q, %v", got, ok)
	}
	if got, ok := work.URL(); !ok || got != "https://example.invalid/work" {
		t.Errorf("URL() = %q, %v", got, ok)
	}
	keys := work.HeaderKeys()
	if len(keys) != 2 || keys[0] != "Authorization" || keys[1] != "User-Agent" {
		t.Errorf("HeaderKeys() = %#v", keys)
	}
}

func mappingValue(node *yaml.Node, key string) *yaml.Node {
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

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
