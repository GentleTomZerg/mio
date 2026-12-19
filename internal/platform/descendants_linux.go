//go:build linux

package platform

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// DescendantPIDs returns all live descendant PIDs of root in breadth-first
// order.
func DescendantPIDs(root int) ([]int, error) {
	if root <= 0 {
		return nil, nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("list process parents: %w", err)
	}
	children := make(map[int][]int)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		text := string(data)
		close := strings.LastIndexByte(text, ')')
		if close < 0 || close+2 > len(text) {
			continue
		}
		fields := strings.Fields(text[close+2:])
		if len(fields) < 2 {
			continue
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		children[ppid] = append(children[ppid], pid)
	}
	return descendantsFromLinux(root, children), nil
}

func descendantsFromLinux(root int, children map[int][]int) []int {
	result := make([]int, 0)
	queue := append([]int(nil), children[root]...)
	sort.Ints(queue)
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		result = append(result, pid)
		next := append([]int(nil), children[pid]...)
		sort.Ints(next)
		queue = append(queue, next...)
	}
	return result
}
