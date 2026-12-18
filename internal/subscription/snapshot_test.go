package subscription

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/GentleTomZerg/mio/internal/config"
)

func parseDefinition(t *testing.T, document string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(document), &doc); err != nil {
		t.Fatalf("unmarshal definition: %v", err)
	}
	if doc.Kind == yaml.DocumentNode && len(doc.Content) == 1 {
		return doc.Content[0]
	}
	return &doc
}

func TestLoadSnapshot(t *testing.T) {
	dir := t.TempDir()
	provider := config.Provider{Name: "work", Definition: parseDefinition(t, "type: http\npath: ./proxy_providers/work.yaml\n")}
	upstream := filepath.Join(dir, "mihomo")
	snapshot, err := LoadSnapshot(provider, upstream)
	if err != nil {
		t.Fatalf("LoadSnapshot(missing) error = %v", err)
	}
	wantPath := filepath.Join(upstream, "proxy_providers", "work.yaml")
	if snapshot.Path != wantPath || snapshot.Exists || snapshot.Node != nil || !snapshot.ModTime.IsZero() {
		t.Errorf("missing snapshot = %#v", snapshot)
	}

	if err := os.MkdirAll(filepath.Dir(wantPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wantPath, []byte("proxies: []\nhosts:\n  remote: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mtime := time.Now().Add(-90 * time.Second)
	if err := os.Chtimes(wantPath, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	snapshot, err = LoadSnapshot(provider, upstream)
	if err != nil {
		t.Fatalf("LoadSnapshot(present) error = %v", err)
	}
	if !snapshot.Exists || snapshot.Path != wantPath || snapshot.Node == nil || snapshot.ModTime.IsZero() {
		t.Errorf("present snapshot = %#v", snapshot)
	}

	noPath := config.Provider{Name: "none", Definition: parseDefinition(t, "type: file\n")}
	snapshot, err = LoadSnapshot(noPath, upstream)
	if err != nil || snapshot.Path != "" || snapshot.Exists || snapshot.Node != nil {
		t.Errorf("no-path snapshot = %#v, err = %v", snapshot, err)
	}

	badProvider := config.Provider{Name: "bad", Definition: parseDefinition(t, "type: file\npath: ./bad.yaml\n")}
	if err := os.WriteFile(filepath.Join(upstream, "bad.yaml"), []byte("[unclosed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(badProvider, upstream); err == nil || !strings.Contains(err.Error(), "bad.yaml") {
		t.Errorf("LoadSnapshot(bad) error = %v", err)
	}
}

func TestCachePathResolvesRelativeToUpstreamHome(t *testing.T) {
	provider := config.Provider{Name: "work", Definition: parseDefinition(t, "type: file\npath: ./proxy_providers/work.yaml\n")}
	path, ok := CachePath(provider, "/tmp/mihomo-home")
	if !ok || path != filepath.Clean("/tmp/mihomo-home/proxy_providers/work.yaml") {
		t.Errorf("CachePath() = %q, %v", path, ok)
	}

	absolute := config.Provider{Name: "work", Definition: parseDefinition(t, "type: file\npath: /var/cache/work.yaml\n")}
	path, ok = CachePath(absolute, "/tmp/mihomo-home")
	if !ok || path != "/var/cache/work.yaml" {
		t.Errorf("CachePath(absolute) = %q, %v", path, ok)
	}

	none := config.Provider{Name: "none", Definition: parseDefinition(t, "type: file\n")}
	if path, ok := CachePath(none, "/tmp/mihomo-home"); ok || path != "" {
		t.Errorf("CachePath(none) = %q, %v", path, ok)
	}
}
