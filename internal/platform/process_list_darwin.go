//go:build darwin

package platform

import (
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
)

// List returns identity evidence for all live processes visible to the user.
func List() ([]ProcessIdentity, error) {
	cmd := exec.Command("ps", "-axo", "pid=")
	cmd.Env = psEnv()
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	pids := make([]int, 0)
	for _, field := range strings.Fields(string(out)) {
		pid, err := strconv.Atoi(field)
		if err != nil || pid <= 0 {
			continue
		}
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	identities := make([]ProcessIdentity, 0, len(pids))
	for _, pid := range pids {
		identity, err := Inspect(pid)
		if err != nil {
			continue
		}
		identities = append(identities, identity)
	}
	return identities, nil
}
