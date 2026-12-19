//go:build linux

package platform

import (
	"fmt"
	"os"
	"sort"
	"strconv"
)

// List returns identity evidence for all live processes visible to the user.
func List() ([]ProcessIdentity, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	pids := make([]int, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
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
