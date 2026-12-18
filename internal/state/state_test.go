package state

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSaveLoadPrivateAndAtomic(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}

	record := Record{
		Version:            Version,
		SelectedProvider:   "work",
		Deployment:         &Deployment{Provider: "travel", Generation: "0000042"},
		PreviousGeneration: "0000041",
		Instance: &Instance{
			PID:        1234,
			StartedAt:  timeUTC("2026-12-16T06:22:00Z"),
			StartToken: "token",
			Executable: "/usr/bin/mihomo",
			Arguments:  []string{"/usr/bin/mihomo", "-d", "/home", "-f", "/runtime.yaml"},
			UID:        501,
		},
	}
	if err := Save(stateDir, record); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	assertMode(t, stateDir, 0o700)
	assertMode(t, filepath.Join(stateDir, "state.json"), 0o600)

	got, err := Load(stateDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got.Version != Version || got.SelectedProvider != "work" || got.Deployment == nil || got.Deployment.Provider != "travel" || got.Deployment.Generation != "0000042" {
		t.Fatalf("Load() = %#v", got)
	}
	if got.PreviousGeneration != "0000041" || got.Instance == nil || got.Instance.PID != 1234 || got.Instance.StartToken != "token" {
		t.Fatalf("Load() identity = %#v", got)
	}
	if len(got.Instance.Arguments) != 5 || got.Instance.Arguments[4] != "/runtime.yaml" {
		t.Fatalf("Load() arguments = %#v", got.Instance.Arguments)
	}

	entries, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".mio-") {
			t.Errorf("leftover temporary file %q", entry.Name())
		}
	}

	// Replacing an existing record replaces its content atomically and stays private.
	if err := os.Chmod(filepath.Join(stateDir, "state.json"), 0o644); err != nil {
		t.Fatal(err)
	}
	record.SelectedProvider = ""
	record.Deployment = nil
	record.Instance = nil
	if err := Save(stateDir, record); err != nil {
		t.Fatalf("Save(replace) error = %v", err)
	}
	assertMode(t, filepath.Join(stateDir, "state.json"), 0o600)
	got, err = Load(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if got.SelectedProvider != "" || got.Deployment != nil || got.Instance != nil {
		t.Fatalf("Load() after replace = %#v", got)
	}
}

func TestLoadMissingAndMalformedState(t *testing.T) {
	root := t.TempDir()
	record, err := Load(filepath.Join(root, "missing"))
	if err != nil {
		t.Fatalf("Load(missing) error = %v", err)
	}
	if record.Version != 0 || record.Deployment != nil || record.Instance != nil {
		t.Fatalf("Load(missing) = %#v", record)
	}

	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "state.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(stateDir); err == nil {
		t.Fatal("Load(malformed) expected error")
	}
}

func TestPendingSaveLoadClear(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	pending, exists, err := LoadPending(stateDir)
	if err != nil {
		t.Fatalf("LoadPending(missing) error = %v", err)
	}
	if exists || pending.Operation != "" {
		t.Fatalf("LoadPending(missing) = %#v, %v", pending, exists)
	}
	want := Pending{
		Operation:         "start",
		Phase:             "activating",
		WasRunning:        true,
		Previous:          "0000041",
		PreviousSelection: "work",
		Candidate:         "0000042",
		CandidateProvider: "travel",
		IntendedSelection: "work",
		Instance:          &Instance{PID: 99, StartedAt: timeUTC("2026-12-16T06:22:00Z")},
	}
	if err := SavePending(stateDir, want); err != nil {
		t.Fatalf("SavePending() error = %v", err)
	}
	assertMode(t, filepath.Join(stateDir, "pending.json"), 0o600)
	got, exists, err := LoadPending(stateDir)
	if err != nil || !exists {
		t.Fatalf("LoadPending() exists=%v err=%v", exists, err)
	}
	if got.Operation != "start" || got.Phase != "activating" || !got.WasRunning || got.Candidate != "0000042" || got.Instance == nil || got.Instance.PID != 99 {
		t.Fatalf("LoadPending() = %#v", got)
	}
	if err := ClearPending(stateDir); err != nil {
		t.Fatalf("ClearPending() error = %v", err)
	}
	if _, exists, err := LoadPending(stateDir); err != nil || exists {
		t.Fatalf("LoadPending() after clear exists=%v err=%v", exists, err)
	}
	if err := ClearPending(stateDir); err != nil {
		t.Fatalf("ClearPending() idempotence error = %v", err)
	}
}

func TestAllocateGenerationUniquePrivateAndImmutable(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	id, runtimePath, err := AllocateGeneration(stateDir, []byte("first: true\n"))
	if err != nil {
		t.Fatalf("AllocateGeneration() error = %v", err)
	}
	if id != "0000001" {
		t.Errorf("id = %q, want 0000001", id)
	}
	assertMode(t, stateDir, 0o700)
	assertMode(t, filepath.Join(stateDir, "generations"), 0o700)
	assertMode(t, filepath.Dir(runtimePath), 0o700)
	assertMode(t, runtimePath, 0o600)
	got, err := ReadRuntime(stateDir, id)
	if err != nil {
		t.Fatalf("ReadRuntime() error = %v", err)
	}
	if string(got) != "first: true\n" {
		t.Errorf("runtime = %q", got)
	}

	// Existing higher generations advance allocation; invalid names are ignored.
	if err := os.MkdirAll(filepath.Join(stateDir, "generations", "0000041"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stateDir, "generations", "not-a-number"), 0o700); err != nil {
		t.Fatal(err)
	}
	id2, runtimePath2, err := AllocateGeneration(stateDir, []byte("second: true\n"))
	if err != nil {
		t.Fatalf("AllocateGeneration(second) error = %v", err)
	}
	if id2 != "0000042" {
		t.Errorf("id2 = %q, want 0000042", id2)
	}
	if runtimePath == runtimePath2 {
		t.Fatal("generation paths are not unique")
	}
	// The committed generation is not rewritten by later allocations.
	got, err = ReadRuntime(stateDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "first: true\n" {
		t.Errorf("first generation changed to %q", got)
	}

	// Pruning retains only named generations.
	if err := PruneGenerations(stateDir, id2); err != nil {
		t.Fatalf("PruneGenerations() error = %v", err)
	}
	if _, err := os.Stat(filepath.Dir(runtimePath)); !os.IsNotExist(err) {
		t.Errorf("pruned generation still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(runtimePath2)); err != nil {
		t.Errorf("kept generation missing: %v", err)
	}
	if err := RemoveGeneration(stateDir, id2); err != nil {
		t.Fatalf("RemoveGeneration() error = %v", err)
	}
	if err := RemoveGeneration(stateDir, id2); err != nil {
		t.Fatalf("RemoveGeneration() idempotence error = %v", err)
	}
	if _, err := RuntimePath(stateDir, "../escape"); err == nil {
		t.Error("RuntimePath() accepted traversal generation")
	}
}

func TestLockContentionMetadataAndStaleFile(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	if err := EnsurePrivateDir(stateDir); err != nil {
		t.Fatal(err)
	}
	// A stale metadata file without a kernel lock must not block acquisition.
	stale := `{"operation":"stale","pid":99999}`
	if err := os.WriteFile(filepath.Join(stateDir, "mio.lock"), []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireLock(stateDir, "start")
	if err != nil {
		t.Fatalf("AcquireLock() over stale file error = %v", err)
	}
	assertMode(t, filepath.Join(stateDir, "mio.lock"), 0o600)

	second, err := AcquireLock(stateDir, "stop")
	if err == nil {
		_ = second.Release()
		t.Fatal("second AcquireLock() succeeded while lock held")
	}
	if !errors.Is(err, ErrLockBusy) {
		t.Fatalf("second AcquireLock() error = %v, want ErrLockBusy", err)
	}
	var busy *LockBusyError
	if !errors.As(err, &busy) {
		t.Fatalf("error type = %T, want *LockBusyError", err)
	}
	if busy.Operation != "start" || busy.PID != os.Getpid() {
		t.Errorf("busy metadata = %#v, want operation=start pid=%d", busy, os.Getpid())
	}
	if !strings.Contains(err.Error(), "start") || !strings.Contains(err.Error(), "pid") {
		t.Errorf("error = %q, want operation and pid", err)
	}

	if err := lock.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
	third, err := AcquireLock(stateDir, "stop")
	if err != nil {
		t.Fatalf("AcquireLock() after release error = %v", err)
	}
	if err := third.Release(); err != nil {
		t.Fatal(err)
	}
	if err := third.Release(); err != nil {
		t.Fatalf("second Release() error = %v", err)
	}
}

func timeUTC(value string) time.Time {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		panic(err)
	}
	return parsed
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s permissions = %o, want %o", path, got, want)
	}
}

func TestDNSPersistsPrivateRecordAndClears(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	if _, exists, err := LoadDNS(stateDir); err != nil || exists {
		t.Fatalf("LoadDNS(missing) exists=%v err=%v", exists, err)
	}
	record := DNSRecord{
		Version:  Version,
		Service:  "Thunderbolt Bridge",
		Original: DNSValue{Mode: "explicit", Servers: []string{"203.0.113.10", "203.0.113.20"}},
		Applied:  DNSValue{Mode: "explicit", Servers: []string{"198.18.0.2"}},
	}
	if err := SaveDNS(stateDir, record); err != nil {
		t.Fatalf("SaveDNS() error = %v", err)
	}
	assertMode(t, stateDir, 0o700)
	assertMode(t, filepath.Join(stateDir, "dns.json"), 0o600)
	loaded, exists, err := LoadDNS(stateDir)
	if err != nil || !exists {
		t.Fatalf("LoadDNS() exists=%v err=%v", exists, err)
	}
	if loaded.Service != record.Service || loaded.Original.Mode != "explicit" || len(loaded.Original.Servers) != 2 || loaded.Original.Servers[0] != "203.0.113.10" || loaded.Original.Servers[1] != "203.0.113.20" {
		t.Fatalf("loaded DNS record = %#v", loaded)
	}
	if loaded.Applied.Mode != "explicit" || len(loaded.Applied.Servers) != 1 || loaded.Applied.Servers[0] != "198.18.0.2" {
		t.Fatalf("loaded applied DNS = %#v", loaded.Applied)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "dns.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadDNS(stateDir); err == nil {
		t.Fatal("LoadDNS(malformed) expected error")
	}
	if err := SaveDNS(stateDir, record); err != nil {
		t.Fatal(err)
	}
	if err := ClearDNS(stateDir); err != nil {
		t.Fatalf("ClearDNS() error = %v", err)
	}
	if _, exists, err := LoadDNS(stateDir); err != nil || exists {
		t.Fatalf("after ClearDNS exists=%v err=%v", exists, err)
	}
	if err := ClearDNS(stateDir); err != nil {
		t.Fatalf("repeated ClearDNS() error = %v", err)
	}
}
