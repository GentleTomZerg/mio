//go:build linux

package platform

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// ListCommandLines returns pid -> arguments for all visible processes by
// reading procfs cmdline files without inspecting full process identity.
func ListCommandLines() (map[int][]string, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("list process arguments: %w", err)
	}
	result := make(map[int][]string)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
				continue
			}
			continue
		}
		parts := bytes.Split(data, []byte{0})
		args := make([]string, 0, len(parts))
		for _, part := range parts {
			if len(part) == 0 {
				continue
			}
			args = append(args, string(part))
		}
		if len(args) > 0 {
			result[pid] = args
		}
	}
	return result, nil
}
