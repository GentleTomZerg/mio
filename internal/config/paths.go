// Package config loads mio settings and provider definitions.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// PathOptions supplies the process inputs used to resolve paths once.
type PathOptions struct {
	// ConfigDirFlag is the value of --config-dir when explicitly supplied.
	ConfigDirFlag string
	Getenv        func(string) string
	HomeDir       string
	WorkingDir    string
}

// Paths are the resolved locations for one invocation.
type Paths struct {
	ConfigDir    string
	StateDir     string
	UpstreamHome string
}

// ResolvePaths resolves mio-owned paths with the documented precedence:
// explicit flag, environment, XDG, then home defaults. Empty environment
// variables are ignored, a leading ~/ expands as the invoking user, and
// relative values resolve from the caller's working directory.
func ResolvePaths(opts PathOptions) (Paths, error) {
	if opts.Getenv == nil {
		opts.Getenv = os.Getenv
	}
	if opts.HomeDir == "" {
		return Paths{}, fmt.Errorf("resolve paths: user home directory is unavailable")
	}
	if opts.WorkingDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return Paths{}, fmt.Errorf("resolve paths: determine working directory: %w", err)
		}
		opts.WorkingDir = wd
	}

	configDir := firstNonEmpty(
		opts.ConfigDirFlag,
		opts.Getenv("MIO_CONFIG_DIR"),
		xdgJoin(opts.Getenv("XDG_CONFIG_HOME"), "mio"),
		filepath.Join(opts.HomeDir, ".config", "mio"),
	)
	stateDir := firstNonEmpty(
		opts.Getenv("MIO_STATE_DIR"),
		xdgJoin(opts.Getenv("XDG_STATE_HOME"), "mio"),
		filepath.Join(opts.HomeDir, ".local", "state", "mio"),
	)
	upstreamHome := filepath.Join(opts.HomeDir, ".config", "mihomo")

	return Paths{
		ConfigDir:    normalizeMioPath(configDir, opts.HomeDir, opts.WorkingDir),
		StateDir:     normalizeMioPath(stateDir, opts.HomeDir, opts.WorkingDir),
		UpstreamHome: normalizeMioPath(upstreamHome, opts.HomeDir, opts.WorkingDir),
	}, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func xdgJoin(base, name string) string {
	if base == "" {
		return ""
	}
	return filepath.Join(base, name)
}

func normalizeMioPath(path, home, workingDir string) string {
	if path == "~" {
		path = home
	} else if strings.HasPrefix(path, "~/") {
		path = filepath.Join(home, strings.TrimPrefix(path, "~/"))
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(workingDir, path)
	}
	return filepath.Clean(path)
}
