package config

import (
	"path/filepath"
	"testing"
)

func TestResolvePathsPrecedence(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", "tom")
	cwd := filepath.Join(string(filepath.Separator), "work", "project")

	tests := []struct {
		name       string
		flag       string
		env        map[string]string
		home       string
		wantConfig string
		wantState  string
		wantUpstrm string
	}{
		{
			name:       "defaults",
			home:       home,
			wantConfig: filepath.Join(home, ".config", "mio"),
			wantState:  filepath.Join(home, ".local", "state", "mio"),
			wantUpstrm: filepath.Join(home, ".config", "mihomo"),
		},
		{
			name: "xdg",
			env: map[string]string{
				"XDG_CONFIG_HOME": "/xdg/config",
				"XDG_STATE_HOME":  "/xdg/state",
			},
			home:       home,
			wantConfig: "/xdg/config/mio",
			wantState:  "/xdg/state/mio",
			wantUpstrm: filepath.Join(home, ".config", "mihomo"),
		},
		{
			name: "environment overrides xdg",
			env: map[string]string{
				"XDG_CONFIG_HOME": "/xdg/config",
				"XDG_STATE_HOME":  "/xdg/state",
				"MIO_CONFIG_DIR":  "/env/config",
				"MIO_STATE_DIR":   "/env/state",
			},
			home:       home,
			wantConfig: "/env/config",
			wantState:  "/env/state",
			wantUpstrm: filepath.Join(home, ".config", "mihomo"),
		},
		{
			name: "flag overrides environment",
			flag: "/flag/config",
			env: map[string]string{
				"MIO_CONFIG_DIR": "/env/config",
				"MIO_STATE_DIR":  "/env/state",
			},
			home:       home,
			wantConfig: "/flag/config",
			wantState:  "/env/state",
			wantUpstrm: filepath.Join(home, ".config", "mihomo"),
		},
		{
			name: "empty environment ignored",
			env: map[string]string{
				"MIO_CONFIG_DIR":  "",
				"MIO_STATE_DIR":   "",
				"XDG_CONFIG_HOME": "",
				"XDG_STATE_HOME":  "",
			},
			home:       home,
			wantConfig: filepath.Join(home, ".config", "mio"),
			wantState:  filepath.Join(home, ".local", "state", "mio"),
			wantUpstrm: filepath.Join(home, ".config", "mihomo"),
		},
		{
			name: "tilde expands as user",
			env: map[string]string{
				"MIO_CONFIG_DIR": "~/custom-config",
				"MIO_STATE_DIR":  "~/custom-state",
			},
			home:       home,
			wantConfig: filepath.Join(home, "custom-config"),
			wantState:  filepath.Join(home, "custom-state"),
			wantUpstrm: filepath.Join(home, ".config", "mihomo"),
		},
		{
			name: "relative values resolve from caller",
			flag: "relative-config",
			env: map[string]string{
				"MIO_STATE_DIR": "relative-state",
			},
			home:       home,
			wantConfig: filepath.Join(cwd, "relative-config"),
			wantState:  filepath.Join(cwd, "relative-state"),
			wantUpstrm: filepath.Join(home, ".config", "mihomo"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			paths, err := ResolvePaths(PathOptions{
				ConfigDirFlag: tt.flag,
				Getenv: func(key string) string {
					return tt.env[key]
				},
				HomeDir:    tt.home,
				WorkingDir: cwd,
			})
			if err != nil {
				t.Fatalf("ResolvePaths() error = %v", err)
			}
			if paths.ConfigDir != tt.wantConfig {
				t.Errorf("ConfigDir = %q, want %q", paths.ConfigDir, tt.wantConfig)
			}
			if paths.StateDir != tt.wantState {
				t.Errorf("StateDir = %q, want %q", paths.StateDir, tt.wantState)
			}
			if paths.UpstreamHome != tt.wantUpstrm {
				t.Errorf("UpstreamHome = %q, want %q", paths.UpstreamHome, tt.wantUpstrm)
			}
		})
	}
}

func TestResolvePathsRequiresHome(t *testing.T) {
	_, err := ResolvePaths(PathOptions{
		Getenv:     func(string) string { return "" },
		WorkingDir: "/tmp",
	})
	if err == nil {
		t.Fatal("ResolvePaths() expected an error without a home directory")
	}
}
