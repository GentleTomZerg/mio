package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"go.yaml.in/yaml/v3"
)

// MihomoPreferences locates the upstream executable and home directory.
type MihomoPreferences struct {
	Binary string
	Home   string
}

// HealthPreferences bounds startup and probe checks.
type HealthPreferences struct {
	StartupTimeout time.Duration
	ProbeTimeout   time.Duration
	Probes         []string
}

// DNSPreferences controls managed system DNS.
type DNSPreferences struct {
	Manage         bool
	NetworkService string
	Server         string
}

// Preferences holds typed mio-owned settings from mio.yaml.
type Preferences struct {
	DefaultProvider string
	Mihomo          MihomoPreferences
	Health          HealthPreferences
	DNS             DNSPreferences
}

// PreferencesOptions supplies path and platform context for loading settings.
type PreferencesOptions struct {
	HomeDir    string
	WorkingDir string
	GOOS       string
}

// DefaultPreferences returns the documented defaults for the target OS.
func DefaultPreferences(goos string) Preferences {
	if goos == "" {
		goos = runtime.GOOS
	}
	return Preferences{
		Mihomo: MihomoPreferences{
			Binary: "mihomo",
			Home:   "~/.config/mihomo",
		},
		Health: HealthPreferences{
			StartupTimeout: 20 * time.Second,
			ProbeTimeout:   5 * time.Second,
			Probes: []string{
				"https://www.gstatic.com/generate_204",
				"https://www.youtube.com",
			},
		},
		DNS: DNSPreferences{
			Manage:         goos == "darwin",
			NetworkService: "auto",
			Server:         "198.18.0.2",
		},
	}
}

// DefaultPreferencesFor resolves default preferences for the supplied path context.
func DefaultPreferencesFor(opts PreferencesOptions) Preferences {
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	if opts.HomeDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			opts.HomeDir = home
		}
	}
	if opts.WorkingDir == "" {
		if wd, err := os.Getwd(); err == nil {
			opts.WorkingDir = wd
		}
	}
	prefs := DefaultPreferences(opts.GOOS)
	prefs.Mihomo.Home = normalizeMioPath(prefs.Mihomo.Home, opts.HomeDir, opts.WorkingDir)
	return prefs
}

// LoadPreferences loads mio.yaml if present and applies omitted defaults.
func LoadPreferences(path string, opts PreferencesOptions) (Preferences, error) {
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	if opts.HomeDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return Preferences{}, fmt.Errorf("resolve user home directory: %w", err)
		}
		opts.HomeDir = home
	}
	if opts.WorkingDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return Preferences{}, fmt.Errorf("resolve working directory: %w", err)
		}
		opts.WorkingDir = wd
	}

	prefs := DefaultPreferencesFor(opts)

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return prefs, nil
		}
		return Preferences{}, fmt.Errorf("read preferences %s: %w", path, err)
	}
	root, err := decodeRoot(path, data)
	if err != nil {
		return Preferences{}, err
	}
	if root == nil {
		return prefs, nil
	}
	top, err := strictMappingEntries(root, path, "preferences")
	if err != nil {
		return Preferences{}, err
	}
	for _, entry := range top {
		switch entry.key.Value {
		case "default-provider":
			value, err := scalarString(entry.value, path, "default-provider")
			if err != nil {
				return Preferences{}, err
			}
			if value == "" {
				return Preferences{}, errorAt(path, entry.value, "default-provider must not be empty")
			}
			prefs.DefaultProvider = value
		case "mihomo":
			if err := parseMihomoPreferences(&prefs, entry.value, path, opts); err != nil {
				return Preferences{}, err
			}
		case "health":
			if err := parseHealthPreferences(&prefs, entry.value, path); err != nil {
				return Preferences{}, err
			}
		case "dns":
			if err := parseDNSPreferences(&prefs, entry.value, path); err != nil {
				return Preferences{}, err
			}
		default:
			return Preferences{}, errorAt(path, entry.key, "unknown preference %q", entry.key.Value)
		}
	}
	return prefs, nil
}

func parseMihomoPreferences(prefs *Preferences, node *yaml.Node, file string, opts PreferencesOptions) error {
	entries, err := strictMappingEntries(node, file, "mihomo preferences")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		switch entry.key.Value {
		case "binary":
			value, err := scalarString(entry.value, file, "mihomo.binary")
			if err != nil {
				return err
			}
			if value == "" {
				return errorAt(file, entry.value, "mihomo.binary must not be empty")
			}
			prefs.Mihomo.Binary = expandLeadingTilde(value, opts.HomeDir)
		case "home":
			value, err := scalarString(entry.value, file, "mihomo.home")
			if err != nil {
				return err
			}
			if value == "" {
				return errorAt(file, entry.value, "mihomo.home must not be empty")
			}
			prefs.Mihomo.Home = normalizeMioPath(value, opts.HomeDir, opts.WorkingDir)
		default:
			return errorAt(file, entry.key, "unknown mihomo preference %q", entry.key.Value)
		}
	}
	return nil
}

func parseHealthPreferences(prefs *Preferences, node *yaml.Node, file string) error {
	entries, err := strictMappingEntries(node, file, "health preferences")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		switch entry.key.Value {
		case "startup-timeout":
			duration, err := parseDuration(entry.value, file, "health.startup-timeout")
			if err != nil {
				return err
			}
			prefs.Health.StartupTimeout = duration
		case "probe-timeout":
			duration, err := parseDuration(entry.value, file, "health.probe-timeout")
			if err != nil {
				return err
			}
			prefs.Health.ProbeTimeout = duration
		case "probes":
			probes, err := parseProbes(entry.value, file)
			if err != nil {
				return err
			}
			prefs.Health.Probes = probes
		default:
			return errorAt(file, entry.key, "unknown health preference %q", entry.key.Value)
		}
	}
	return nil
}

func parseDNSPreferences(prefs *Preferences, node *yaml.Node, file string) error {
	entries, err := strictMappingEntries(node, file, "dns preferences")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		switch entry.key.Value {
		case "manage":
			value, err := scalarBool(entry.value, file, "dns.manage")
			if err != nil {
				return err
			}
			prefs.DNS.Manage = value
		case "network-service":
			value, err := scalarString(entry.value, file, "dns.network-service")
			if err != nil {
				return err
			}
			if value == "" {
				return errorAt(file, entry.value, "dns.network-service must not be empty")
			}
			prefs.DNS.NetworkService = value
		case "server":
			value, err := scalarString(entry.value, file, "dns.server")
			if err != nil {
				return err
			}
			if value == "" {
				return errorAt(file, entry.value, "dns.server must not be empty")
			}
			if net.ParseIP(value) == nil {
				return errorAt(file, entry.value, "dns.server must be an IP address")
			}
			prefs.DNS.Server = value
		default:
			return errorAt(file, entry.key, "unknown dns preference %q", entry.key.Value)
		}
	}
	return nil
}

func expandLeadingTilde(path, home string) string {
	if path == "~" {
		return home
	}
	if len(path) >= 2 && path[:2] == "~/" {
		return filepath.Join(home, path[2:])
	}
	return path
}

func parseDuration(node *yaml.Node, file, field string) (time.Duration, error) {
	raw, err := scalarString(node, file, field)
	if err != nil {
		return 0, err
	}
	duration, err := time.ParseDuration(raw)
	if err != nil {
		return 0, errorAt(file, node, "invalid %s: %v", field, err)
	}
	if duration <= 0 {
		return 0, errorAt(file, node, "%s must be a positive duration", field)
	}
	return duration, nil
}

func parseProbes(node *yaml.Node, file string) ([]string, error) {
	node = resolveAliasNode(node)
	if node == nil || node.Kind != yaml.SequenceNode {
		return nil, errorAt(file, node, "health.probes must be a list of URLs")
	}
	if len(node.Content) == 0 {
		return nil, errorAt(file, node, "health.probes must not be empty")
	}
	probes := make([]string, 0, len(node.Content))
	for _, item := range node.Content {
		item = resolveAliasNode(item)
		raw, err := scalarString(item, file, "health.probes entry")
		if err != nil {
			return nil, err
		}
		parsed, err := url.Parse(raw)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return nil, errorAt(file, item, "invalid health probe URL: expected an absolute http or https URL")
		}
		probes = append(probes, raw)
	}
	return probes, nil
}
