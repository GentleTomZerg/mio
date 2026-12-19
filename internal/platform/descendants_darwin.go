//go:build darwin

package platform

import (
	"fmt"
	"os/exec"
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
	cmd := exec.Command("ps", "-axo", "pid=,ppid=")
	cmd.Env = psEnv()
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list process parents: %w", err)
	}
	children := make(map[int][]int)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid, errPID := strconv.Atoi(fields[0])
		ppid, errPPID := strconv.Atoi(fields[1])
		if errPID != nil || errPPID != nil || pid <= 0 {
			continue
		}
		children[ppid] = append(children[ppid], pid)
	}
	return descendantsFrom(root, children), nil
}

func descendantsFrom(root int, children map[int][]int) []int {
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
