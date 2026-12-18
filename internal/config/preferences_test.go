package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadPreferencesDefaultsWhenMissingOrEmpty(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	cwd := filepath.Join(dir, "work")

	missing := filepath.Join(dir, "missing.yaml")
	prefs, err := LoadPreferences(missing, PreferencesOptions{
		HomeDir:    home,
		WorkingDir: cwd,
		GOOS:       "darwin",
	})
	if err != nil {
		t.Fatalf("LoadPreferences(missing) error = %v", err)
	}
	assertDefaults(t, prefs, home, "darwin")

	empty := writeFile(t, dir, "empty.yaml", "{}\n")
	prefs, err = LoadPreferences(empty, PreferencesOptions{
		HomeDir:    home,
		WorkingDir: cwd,
		GOOS:       "linux",
	})
	if err != nil {
		t.Fatalf("LoadPreferences(empty) error = %v", err)
	}
	assertDefaults(t, prefs, home, "linux")
	if prefs.DNS.Manage {
		t.Error("DNS.Manage = true on linux, want false")
	}
}

func assertDefaults(t *testing.T, prefs Preferences, home, goos string) {
	t.Helper()
	if prefs.DefaultProvider != "" {
		t.Errorf("DefaultProvider = %q, want empty", prefs.DefaultProvider)
	}
	if prefs.Mihomo.Binary != "mihomo" {
		t.Errorf("Mihomo.Binary = %q, want mihomo", prefs.Mihomo.Binary)
	}
	if want := filepath.Join(home, ".config", "mihomo"); prefs.Mihomo.Home != want {
		t.Errorf("Mihomo.Home = %q, want %q", prefs.Mihomo.Home, want)
	}
	if prefs.Health.StartupTimeout != 20*time.Second {
		t.Errorf("StartupTimeout = %v, want 20s", prefs.Health.StartupTimeout)
	}
	if prefs.Health.ProbeTimeout != 5*time.Second {
		t.Errorf("ProbeTimeout = %v, want 5s", prefs.Health.ProbeTimeout)
	}
	wantProbes := []string{"https://www.gstatic.com/generate_204", "https://www.youtube.com"}
	if len(prefs.Health.Probes) != len(wantProbes) {
		t.Fatalf("Probes = %#v, want %#v", prefs.Health.Probes, wantProbes)
	}
	for i := range wantProbes {
		if prefs.Health.Probes[i] != wantProbes[i] {
			t.Errorf("Probes[%d] = %q, want %q", i, prefs.Health.Probes[i], wantProbes[i])
		}
	}
	if prefs.DNS.Manage != (goos == "darwin") {
		t.Errorf("DNS.Manage = %v on %s", prefs.DNS.Manage, goos)
	}
	if prefs.DNS.NetworkService != "auto" {
		t.Errorf("DNS.NetworkService = %q, want auto", prefs.DNS.NetworkService)
	}
	if prefs.DNS.Server != "198.18.0.2" {
		t.Errorf("DNS.Server = %q, want 198.18.0.2", prefs.DNS.Server)
	}
}

func TestLoadPreferencesParsesExplicitSettings(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	cwd := filepath.Join(dir, "work")
	path := writeFile(t, dir, "mio.yaml", `
default-provider: work
mihomo:
  binary: /opt/mihomo
  home: ~/custom-mihomo
health:
  startup-timeout: 30s
  probe-timeout: 2s
  probes:
    - https://example.invalid/probe
dns:
  manage: false
  network-service: Wi-Fi
  server: 198.18.0.3
`)

	prefs, err := LoadPreferences(path, PreferencesOptions{
		HomeDir:    home,
		WorkingDir: cwd,
		GOOS:       "darwin",
	})
	if err != nil {
		t.Fatalf("LoadPreferences() error = %v", err)
	}
	if prefs.DefaultProvider != "work" {
		t.Errorf("DefaultProvider = %q, want work", prefs.DefaultProvider)
	}
	if prefs.Mihomo.Binary != "/opt/mihomo" {
		t.Errorf("Mihomo.Binary = %q", prefs.Mihomo.Binary)
	}
	if want := filepath.Join(home, "custom-mihomo"); prefs.Mihomo.Home != want {
		t.Errorf("Mihomo.Home = %q, want %q", prefs.Mihomo.Home, want)
	}
	if prefs.Health.StartupTimeout != 30*time.Second || prefs.Health.ProbeTimeout != 2*time.Second {
		t.Errorf("timeouts = %v/%v, want 30s/2s", prefs.Health.StartupTimeout, prefs.Health.ProbeTimeout)
	}
	if len(prefs.Health.Probes) != 1 || prefs.Health.Probes[0] != "https://example.invalid/probe" {
		t.Errorf("Probes = %#v", prefs.Health.Probes)
	}
	if prefs.DNS.Manage {
		t.Error("DNS.Manage = true, want false")
	}
	if prefs.DNS.NetworkService != "Wi-Fi" {
		t.Errorf("DNS.NetworkService = %q, want Wi-Fi", prefs.DNS.NetworkService)
	}
	if prefs.DNS.Server != "198.18.0.3" {
		t.Errorf("DNS.Server = %q, want 198.18.0.3", prefs.DNS.Server)
	}
}

func TestLoadPreferencesRelativeHomeResolvesFromCaller(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	cwd := filepath.Join(dir, "work")
	path := writeFile(t, dir, "mio.yaml", "mihomo:\n  home: relative-home\n")

	prefs, err := LoadPreferences(path, PreferencesOptions{
		HomeDir:    home,
		WorkingDir: cwd,
		GOOS:       "linux",
	})
	if err != nil {
		t.Fatalf("LoadPreferences() error = %v", err)
	}
	if want := filepath.Join(cwd, "relative-home"); prefs.Mihomo.Home != want {
		t.Errorf("Mihomo.Home = %q, want %q", prefs.Mihomo.Home, want)
	}
}

func TestLoadPreferencesRejectsInvalidSettingsWithLocations(t *testing.T) {
	tests := []struct {
		name     string
		document string
		want     []string
	}{
		{
			name:     "unknown top-level setting",
			document: "default-provider: work\nbogus: true\n",
			want:     []string{"mio.yaml:2:", "bogus", "unknown"},
		},
		{
			name:     "unknown mihomo setting",
			document: "mihomo:\n  binary: mihomo\n  typo: x\n",
			want:     []string{"mio.yaml:3:", "typo", "unknown"},
		},
		{
			name:     "unknown health setting",
			document: "health:\n  probes: [https://example.invalid]\n  retries: 2\n",
			want:     []string{"mio.yaml:3:", "retries", "unknown"},
		},
		{
			name:     "unknown dns setting",
			document: "dns:\n  manage: true\n  nameserver: 1.1.1.1\n",
			want:     []string{"mio.yaml:3:", "nameserver", "unknown"},
		},
		{
			name:     "invalid duration",
			document: "health:\n  startup-timeout: not-a-duration\n",
			want:     []string{"mio.yaml:2:", "startup-timeout", "duration"},
		},
		{
			name:     "non-positive duration",
			document: "health:\n  probe-timeout: 0s\n",
			want:     []string{"mio.yaml:2:", "probe-timeout"},
		},
		{
			name:     "empty probes",
			document: "health:\n  probes: []\n",
			want:     []string{"mio.yaml:2:", "probes", "empty"},
		},
		{
			name:     "invalid probe URL",
			document: "health:\n  probes:\n    - https://example.invalid\n    - not a url\n",
			want:     []string{"mio.yaml:4:", "probe", "URL"},
		},
		{
			name:     "relative probe URL",
			document: "health:\n  probes: [/generate_204]\n",
			want:     []string{"mio.yaml:2:", "probe", "URL"},
		},
		{
			name:     "probe FTP URL",
			document: "health:\n  probes: [ftp://example.invalid/file]\n",
			want:     []string{"mio.yaml:2:", "probe", "URL"},
		},
		{
			name:     "probes wrong kind",
			document: "health:\n  probes: https://example.invalid\n",
			want:     []string{"mio.yaml:2:", "probes", "list"},
		},
		{
			name:     "wrong default provider kind",
			document: "default-provider: [work]\n",
			want:     []string{"mio.yaml:1:", "default-provider"},
		},
		{
			name:     "wrong manage kind",
			document: "dns:\n  manage: 'true'\n",
			want:     []string{"mio.yaml:2:", "manage", "boolean"},
		},
		{
			name:     "invalid dns server",
			document: "dns:\n  server: not-an-address\n",
			want:     []string{"mio.yaml:2:", "server", "IP address"},
		},
		{
			name:     "duplicate key",
			document: "health:\n  probe-timeout: 1s\n  probe-timeout: 2s\n",
			want:     []string{"mio.yaml:3:", "duplicate", "probe-timeout"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeFile(t, dir, "mio.yaml", tt.document)
			_, err := LoadPreferences(path, PreferencesOptions{
				HomeDir:    filepath.Join(dir, "home"),
				WorkingDir: dir,
				GOOS:       "darwin",
			})
			if err == nil {
				t.Fatal("LoadPreferences() expected an error")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want to contain %q", err.Error(), want)
				}
			}
		})
	}
}

func TestLoadPreferencesParseErrorIncludesFile(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "mio.yaml", "health: [unclosed\n")
	_, err := LoadPreferences(path, PreferencesOptions{
		HomeDir:    filepath.Join(dir, "home"),
		WorkingDir: dir,
		GOOS:       "darwin",
	})
	if err == nil {
		t.Fatal("LoadPreferences() expected a parse error")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error = %q, want path %q", err.Error(), path)
	}
}
