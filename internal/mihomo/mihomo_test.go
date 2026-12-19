package mihomo

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestControllerReadyAuthAndFallback(t *testing.T) {
	var versionRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/version":
			versionRequests.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case "/configs":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	controller := NewController(server.URL, "secret-token")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := controller.Ready(ctx); err != nil {
		t.Fatalf("Ready() fallback error = %v", err)
	}
	if versionRequests.Load() != 1 {
		t.Errorf("version requests = %d, want 1", versionRequests.Load())
	}
	if err := NewController(server.URL, "wrong").Ready(ctx); err == nil {
		t.Fatal("Ready(wrong secret) expected error")
	}
	if err := NewController("", "").Ready(ctx); err == nil {
		t.Fatal("Ready(no controller) expected error")
	}
}

func TestControllerProviderLoadedShapes(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		body      string
		wantFound bool
		wantCount int
	}{
		{
			name:      "providers map",
			path:      "/providers/proxies",
			body:      `{"providers":{"work":{"proxies":[{"name":"a"},{"name":"b"}]},"other":{"proxies":[]}}}`,
			wantFound: true,
			wantCount: 2,
		},
		{
			name:      "zero proxies",
			path:      "/providers/proxies",
			body:      `{"providers":{"work":{"proxies":[]}}}`,
			wantFound: true,
			wantCount: 0,
		},
		{
			name:      "missing provider",
			path:      "/providers/proxies",
			body:      `{"providers":{"other":{"proxies":[{"name":"a"}]}}}`,
			wantFound: false,
		},
		{
			name:      "per-name fallback",
			path:      "/providers/proxies/work",
			body:      `{"name":"work","proxies":[{"name":"a"}]}`,
			wantFound: true,
			wantCount: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer sec" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if r.URL.Path == tt.path {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tt.body))
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			found, count, err := NewController(server.URL, "sec").ProviderLoaded(ctx, "work")
			if err != nil {
				t.Fatalf("ProviderLoaded() error = %v", err)
			}
			if found != tt.wantFound || count != tt.wantCount {
				t.Errorf("ProviderLoaded() = %v,%d, want %v,%d", found, count, tt.wantFound, tt.wantCount)
			}
		})
	}
}

func TestControllerDashboardAvailable(t *testing.T) {
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ui/" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(status)
	}))
	defer server.Close()
	ctx := context.Background()
	available, err := NewController(server.URL, "").DashboardAvailable(ctx)
	if err != nil || !available {
		t.Fatalf("DashboardAvailable() = %v,%v want true,nil", available, err)
	}
	status = http.StatusNotFound
	available, err = NewController(server.URL, "").DashboardAvailable(ctx)
	if err != nil || available {
		t.Fatalf("DashboardAvailable(404) = %v,%v want false,nil", available, err)
	}
}

func writeStubMihomo(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stub-mihomo")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProcessValidateAndLaunchStop(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args.txt")
	binary := writeStubMihomo(t, `
if [ "$1" = "-t" ]; then
  exit 0
fi
printf '%s\n' "$@" > "`+argsFile+`"
trap 'exit 0' TERM
while true; do sleep 0.05; done
`)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	logsDir := filepath.Join(root, "state", "logs")
	runtimePath := filepath.Join(root, "runtime.yaml")
	if err := os.WriteFile(runtimePath, []byte("proxies: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	process := NewProcess(binary, home, logsDir)
	ctx := context.Background()
	if err := process.Validate(ctx, runtimePath); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	inst, err := process.Launch(ctx, runtimePath, LaunchOptions{})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	t.Cleanup(func() {
		_ = process.Stop(context.Background(), inst)
	})
	if inst.PID <= 0 || inst.StartToken == "" || inst.Executable == "" || len(inst.Arguments) == 0 {
		t.Fatalf("instance identity incomplete: %#v", inst)
	}
	if _, err := process.Check(inst); err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if info, err := os.Stat(logsDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("logs dir = %v, err=%v", info, err)
	}
	if info, err := os.Stat(filepath.Join(logsDir, "mihomo.log")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("log file = %v, err=%v", info, err)
	}
	var argsData []byte
	deadline := time.Now().Add(2 * time.Second)
	for {
		argsData, err = os.ReadFile(argsFile)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("read args: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	args := strings.Split(strings.TrimSpace(string(argsData)), "\n")
	wantArgs := []string{"-d", home, "-f", runtimePath}
	if len(args) != len(wantArgs) {
		t.Fatalf("launch args = %#v, want %#v", args, wantArgs)
	}
	for i := range wantArgs {
		if args[i] != wantArgs[i] {
			t.Errorf("arg[%d] = %q, want %q", i, args[i], wantArgs[i])
		}
	}

	// Identity mismatch is detected and Stop refuses to signal the live process.
	foreign := inst
	foreign.StartToken = "different"
	if _, err := process.Check(foreign); !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("Check(mismatch) error = %v, want ErrIdentityMismatch", err)
	}
	if err := process.Stop(ctx, foreign); !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("Stop(mismatch) error = %v, want ErrIdentityMismatch", err)
	}
	if _, err := process.Check(inst); err != nil {
		t.Fatalf("mismatched Stop signaled owned process: %v", err)
	}

	if err := process.Stop(ctx, inst); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if _, err := process.Check(inst); !errors.Is(err, ErrProcessExited) {
		t.Fatalf("Check(after stop) error = %v, want ErrProcessExited", err)
	}
	if err := process.Stop(ctx, inst); err != nil {
		t.Fatalf("Stop(already exited) error = %v", err)
	}
}

func TestProcessValidateFailure(t *testing.T) {
	binary := writeStubMihomo(t, "exit 3\n")
	root := t.TempDir()
	process := NewProcess(binary, filepath.Join(root, "home"), "")
	runtimePath := filepath.Join(root, "runtime.yaml")
	if err := os.WriteFile(runtimePath, []byte("proxies: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := process.Validate(context.Background(), runtimePath); err == nil {
		t.Fatal("Validate() expected failure")
	}
}
