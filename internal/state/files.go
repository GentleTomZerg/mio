package state

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// EnsurePrivateDir creates dir if needed and enforces owner-only permissions.
func EnsurePrivateDir(path string) error {
	if path == "" {
		return fmt.Errorf("create private directory: path is empty")
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create private directory %s: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("inspect private directory %s: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("private path %s is not a directory", path)
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return fmt.Errorf("set private directory permissions %s: %w", path, err)
	}
	return nil
}

// AllocateGeneration creates a uniquely named generation directory, writes
// runtime.yaml, and closes it before returning.
func AllocateGeneration(stateDir string, runtime []byte) (string, string, error) {
	if stateDir == "" {
		return "", "", fmt.Errorf("allocate generation: state directory is empty")
	}
	if err := EnsurePrivateDir(stateDir); err != nil {
		return "", "", err
	}
	generationsDir := filepath.Join(stateDir, "generations")
	if err := EnsurePrivateDir(generationsDir); err != nil {
		return "", "", err
	}

	next := nextGenerationNumber(generationsDir)
	for {
		id := fmt.Sprintf("%07d", next)
		dir := filepath.Join(generationsDir, id)
		err := os.Mkdir(dir, 0o700)
		if err != nil {
			if os.IsExist(err) {
				next++
				continue
			}
			return "", "", fmt.Errorf("allocate generation %s: %w", id, err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			_ = os.RemoveAll(dir)
			return "", "", fmt.Errorf("set generation permissions %s: %w", dir, err)
		}

		runtimePath := filepath.Join(dir, "runtime.yaml")
		file, err := os.OpenFile(runtimePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			_ = os.RemoveAll(dir)
			return "", "", fmt.Errorf("create generation runtime %s: %w", runtimePath, err)
		}
		if err := file.Chmod(0o600); err != nil {
			_ = file.Close()
			_ = os.RemoveAll(dir)
			return "", "", fmt.Errorf("set generation runtime permissions %s: %w", runtimePath, err)
		}
		if _, err := file.Write(runtime); err != nil {
			_ = file.Close()
			_ = os.RemoveAll(dir)
			return "", "", fmt.Errorf("write generation runtime %s: %w", runtimePath, err)
		}
		if err := file.Sync(); err != nil {
			_ = file.Close()
			_ = os.RemoveAll(dir)
			return "", "", fmt.Errorf("sync generation runtime %s: %w", runtimePath, err)
		}
		if err := file.Close(); err != nil {
			_ = os.RemoveAll(dir)
			return "", "", fmt.Errorf("close generation runtime %s: %w", runtimePath, err)
		}
		syncDir(dir)
		syncDir(generationsDir)
		return id, runtimePath, nil
	}
}

// ListGenerations returns the valid generation identifiers present under the
// state directory, in directory order. A missing generations directory is
// empty.
func ListGenerations(stateDir string) ([]string, error) {
	generationsDir := filepath.Join(stateDir, "generations")
	entries, err := os.ReadDir(generationsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("list generations %s: %w", generationsDir, err)
	}
	generations := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if err := validateGeneration(entry.Name()); err != nil {
			continue
		}
		generations = append(generations, entry.Name())
	}
	return generations, nil
}

func nextGenerationNumber(generationsDir string) int64 {
	entries, err := os.ReadDir(generationsDir)
	if err != nil {
		return 1
	}
	var max int64
	for _, entry := range entries {
		n, err := strconv.ParseInt(entry.Name(), 10, 64)
		if err != nil || n < 0 {
			continue
		}
		if n > max {
			max = n
		}
	}
	return max + 1
}

// ProtectedPath is one mio-owned state path and its required privacy mode.
type ProtectedPath struct {
	Label string
	Path  string
	Dir   bool
}

// ProtectedPaths lists the durable state paths owned by this package.
func ProtectedPaths(stateDir string) []ProtectedPath {
	paths := []ProtectedPath{
		{Label: "state directory", Path: stateDir, Dir: true},
		{Label: "state.json", Path: filepath.Join(stateDir, "state.json")},
		{Label: "pending.json", Path: filepath.Join(stateDir, "pending.json")},
		{Label: "dns.json", Path: filepath.Join(stateDir, "dns.json")},
		{Label: "mio.lock", Path: filepath.Join(stateDir, "mio.lock")},
		{Label: "logs directory", Path: filepath.Join(stateDir, "logs"), Dir: true},
		{Label: "runtime log", Path: filepath.Join(stateDir, "logs", "mihomo.log")},
		{Label: "generations directory", Path: filepath.Join(stateDir, "generations"), Dir: true},
	}
	entries, err := os.ReadDir(filepath.Join(stateDir, "generations"))
	if err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			dir, err := GenerationDir(stateDir, entry.Name())
			if err != nil {
				continue
			}
			runtimePath, err := RuntimePath(stateDir, entry.Name())
			if err != nil {
				continue
			}
			paths = append(paths,
				ProtectedPath{Label: "generation directory", Path: dir, Dir: true},
				ProtectedPath{Label: "generation runtime", Path: runtimePath},
			)
		}
	}
	return paths
}

// GenerationDir returns the directory for a validated generation id.
func GenerationDir(stateDir, generation string) (string, error) {
	if err := validateGeneration(generation); err != nil {
		return "", err
	}
	return filepath.Join(stateDir, "generations", generation), nil
}

// RuntimePath returns the immutable runtime file path for a generation.
func RuntimePath(stateDir, generation string) (string, error) {
	dir, err := GenerationDir(stateDir, generation)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "runtime.yaml"), nil
}

// ReadRuntime reads the runtime file for a generation.
func ReadRuntime(stateDir, generation string) ([]byte, error) {
	path, err := RuntimePath(stateDir, generation)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read generation runtime %s: %w", path, err)
	}
	return data, nil
}

// RemoveGeneration removes one generation directory if present.
func RemoveGeneration(stateDir, generation string) error {
	dir, err := GenerationDir(stateDir, generation)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove generation %s: %w", dir, err)
	}
	syncDir(filepath.Join(stateDir, "generations"))
	return nil
}

// PruneGenerations removes generation directories not named in keep.
func PruneGenerations(stateDir string, keep ...string) error {
	generationsDir := filepath.Join(stateDir, "generations")
	entries, err := os.ReadDir(generationsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("list generations %s: %w", generationsDir, err)
	}
	keepSet := make(map[string]struct{}, len(keep))
	for _, generation := range keep {
		if generation == "" {
			continue
		}
		if err := validateGeneration(generation); err != nil {
			return err
		}
		keepSet[generation] = struct{}{}
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, ok := keepSet[entry.Name()]; ok {
			continue
		}
		if err := os.RemoveAll(filepath.Join(generationsDir, entry.Name())); err != nil {
			return fmt.Errorf("remove obsolete generation %s: %w", entry.Name(), err)
		}
	}
	syncDir(generationsDir)
	return nil
}

func validateGeneration(generation string) error {
	if generation == "" {
		return fmt.Errorf("generation id must not be empty")
	}
	if generation == "." || generation == ".." || filepath.Base(generation) != generation || strings.ContainsAny(generation, `/\`) {
		return fmt.Errorf("invalid generation id %q", generation)
	}
	return nil
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".mio-"+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("create temporary file for %s: %w", path, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("set permissions for %s: %w", path, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	cleanup = false
	syncDir(dir)
	return nil
}

func syncDir(dir string) {
	file, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = file.Sync()
	_ = file.Close()
}
