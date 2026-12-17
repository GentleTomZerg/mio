package cli

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	configassets "github.com/GentleTomZerg/mio/config"
)

type runResult struct {
	code   int
	stdout string
	stderr string
}

func runCLI(t *testing.T, args []string, env map[string]string, home, cwd, version string) runResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), args, Options{
		Version: version,
		Stdout:  &stdout,
		Stderr:  &stderr,
		Getenv: func(key string) string {
			return env[key]
		},
		HomeDir: func() (string, error) { return home, nil },
		Getwd:   func() (string, error) { return cwd, nil },
	})
	return runResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func TestBareInvocationPrintsHelpWithoutConfig(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")

	res := runCLI(t, nil, nil, home, root, "test")
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, res.stderr)
	}
	if !strings.Contains(res.stdout, "Usage:") {
		t.Errorf("stdout missing usage: %q", res.stdout)
	}
	if !strings.Contains(res.stdout, "init") || !strings.Contains(res.stdout, "version") {
		t.Errorf("stdout missing commands: %q", res.stdout)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Errorf("bare invocation created home directory: err=%v", err)
	}
}

func TestVersionDoesNotLoadConfiguration(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"version"}, Options{
		Version: "v0.1.0-test",
		Stdout:  &stdout,
		Stderr:  &stderr,
		Getenv:  func(string) string { return "/should/not/be/read" },
		HomeDir: func() (string, error) { return "", os.ErrNotExist },
		Getwd:   func() (string, error) { return "", os.ErrNotExist },
	})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", code, stderr.String())
	}
	if got, want := stdout.String(), "v0.1.0-test\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestHelpAndUsageErrors(t *testing.T) {
	root := t.TempDir()
	tests := []struct {
		name     string
		args     []string
		wantCode int
		wantOut  string
		wantErr  string
	}{
		{name: "help flag", args: []string{"--help"}, wantCode: 0, wantOut: "Usage:"},
		{name: "unknown command", args: []string{"bogus"}, wantCode: 2, wantErr: "unknown command"},
		{name: "unknown flag", args: []string{"--bogus"}, wantCode: 2, wantErr: "unknown flag"},
		{name: "version extra arg", args: []string{"version", "extra"}, wantCode: 2, wantErr: "unexpected argument"},
		{name: "init extra arg", args: []string{"init", "extra"}, wantCode: 2, wantErr: "unexpected argument"},
		{name: "init unknown flag", args: []string{"init", "--bogus"}, wantCode: 2, wantErr: "unknown flag"},
		{name: "missing flag value", args: []string{"--config-dir"}, wantCode: 2, wantErr: "flag needs an argument"},
		{name: "print extra arg", args: []string{"init", "--print", "extra"}, wantCode: 2, wantErr: "unexpected argument"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := runCLI(t, tt.args, nil, filepath.Join(root, "home"), root, "test")
			if res.code != tt.wantCode {
				t.Fatalf("exit code = %d, want %d; stdout=%q stderr=%q", res.code, tt.wantCode, res.stdout, res.stderr)
			}
			if tt.wantOut != "" && !strings.Contains(res.stdout, tt.wantOut) {
				t.Errorf("stdout = %q, want to contain %q", res.stdout, tt.wantOut)
			}
			if tt.wantErr != "" && !strings.Contains(res.stderr, tt.wantErr) {
				t.Errorf("stderr = %q, want to contain %q", res.stderr, tt.wantErr)
			}
		})
	}
}

func TestVerboseFlagAccepted(t *testing.T) {
	root := t.TempDir()
	res := runCLI(t, []string{"--verbose", "version"}, nil, root, root, "test")
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, res.stderr)
	}
}

func TestInitCreatesPrivateFilesAndPreservesExisting(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	configDir := filepath.Join(root, "custom", "mio")

	res := runCLI(t, []string{"--config-dir", configDir, "init"}, nil, home, root, "test")
	if res.code != 0 {
		t.Fatalf("first init exit code = %d, want 0; stderr=%q", res.code, res.stderr)
	}

	dirInfo, err := os.Stat(configDir)
	if err != nil {
		t.Fatalf("stat config dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Errorf("config dir permissions = %o, want 700", got)
	}

	for _, name := range exampleFiles {
		path := filepath.Join(configDir, name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Errorf("%s permissions = %o, want 600", name, got)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		want, err := fs.ReadFile(configassets.Examples, name)
		if err != nil {
			t.Fatalf("read embedded %s: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s content does not match embedded example", name)
		}
	}

	customBase := []byte("custom: true\n")
	if err := os.WriteFile(filepath.Join(configDir, "base.yaml"), customBase, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(configDir, "base.yaml"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "providers.yaml"), []byte("proxy-providers: {}\n# SECRET-TOKEN\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(configDir, "mio.yaml")); err != nil {
		t.Fatal(err)
	}

	res = runCLI(t, []string{"--config-dir", configDir, "init"}, nil, home, root, "test")
	if res.code != 0 {
		t.Fatalf("second init exit code = %d, want 0; stderr=%q", res.code, res.stderr)
	}
	if strings.Contains(res.stdout, "SECRET-TOKEN") || strings.Contains(res.stderr, "SECRET-TOKEN") {
		t.Error("init output leaked existing private content")
	}

	gotBase, err := os.ReadFile(filepath.Join(configDir, "base.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBase, customBase) {
		t.Errorf("base.yaml was modified: got %q", gotBase)
	}
	baseInfo, err := os.Stat(filepath.Join(configDir, "base.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := baseInfo.Mode().Perm(); got != 0o640 {
		t.Errorf("existing base.yaml permissions changed to %o, want 640", got)
	}
	if _, err := os.Stat(filepath.Join(configDir, "mio.yaml")); err != nil {
		t.Errorf("missing mio.yaml was not recreated: %v", err)
	}
	if !strings.Contains(res.stdout, "kept "+filepath.Join(configDir, "base.yaml")) {
		t.Errorf("stdout missing kept message: %q", res.stdout)
	}
	if !strings.Contains(res.stdout, "created "+filepath.Join(configDir, "mio.yaml")) {
		t.Errorf("stdout missing created message: %q", res.stdout)
	}
}

func TestInitPrintDoesNotWriteOrReadPrivateValues(t *testing.T) {
	root := t.TempDir()
	existingConfig := filepath.Join(root, "existing")
	if err := os.MkdirAll(existingConfig, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(existingConfig, "providers.yaml"), []byte("SECRET-TOKEN\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"--config-dir", existingConfig, "init", "--print"}, Options{
		Version: "test",
		Stdout:  &stdout,
		Stderr:  &stderr,
		Getenv:  func(string) string { return existingConfig },
		HomeDir: func() (string, error) { return "", os.ErrNotExist },
		Getwd:   func() (string, error) { return "", os.ErrNotExist },
	})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "SECRET-TOKEN") {
		t.Error("print mode leaked existing private content")
	}
	for _, name := range exampleFiles {
		if !strings.Contains(stdout.String(), "# ===== "+name+" =====") {
			t.Errorf("print output missing header for %s", name)
		}
	}
	if !strings.Contains(stdout.String(), "example.invalid") {
		t.Errorf("print output missing embedded provider example: %q", stdout.String())
	}

	got, err := os.ReadFile(filepath.Join(existingConfig, "providers.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "SECRET-TOKEN\n" {
		t.Errorf("existing private file changed to %q", got)
	}
}

func TestInitOperationalFailureExitsOne(t *testing.T) {
	root := t.TempDir()
	configPathAsFile := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(configPathAsFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	res := runCLI(t, []string{"--config-dir", configPathAsFile, "init"}, nil, root, root, "test")
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if res.stderr == "" {
		t.Error("expected operational error on stderr")
	}
}

func TestInitUsesConfigDirPrecedence(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	envConfig := filepath.Join(root, "from-env")
	flagConfig := filepath.Join(root, "from-flag")

	res := runCLI(t, []string{"--config-dir", flagConfig, "init"}, map[string]string{
		"MIO_CONFIG_DIR": envConfig,
	}, home, root, "test")
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, res.stderr)
	}
	if _, err := os.Stat(filepath.Join(flagConfig, "base.yaml")); err != nil {
		t.Errorf("flag config directory was not seeded: %v", err)
	}
	if _, err := os.Stat(envConfig); !os.IsNotExist(err) {
		t.Errorf("environment config directory should not be seeded: err=%v", err)
	}
}
