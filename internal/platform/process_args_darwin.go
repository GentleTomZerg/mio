//go:build darwin

package platform

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// ListCommandLines returns pid -> arguments for all visible processes using a
// single process-table query. It is a cheap pre-filter for owned launch lookup.
func ListCommandLines() (map[int][]string, error) {
	cmd := exec.Command("ps", "-axo", "pid=,args=")
	cmd.Env = psEnv()
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list process arguments: %w", err)
	}
	result := make(map[int][]string)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid <= 0 {
			continue
		}
		result[pid] = fields[1:]
	}
	return result, nil
}
