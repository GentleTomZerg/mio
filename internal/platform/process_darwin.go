//go:build darwin

package platform

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Inspect captures launch identity evidence using ps on macOS.
func Inspect(pid int) (ProcessIdentity, error) {
	if pid <= 0 {
		return ProcessIdentity{}, fmt.Errorf("%w: invalid pid %d", ErrProcessNotFound, pid)
	}
	pidText := strconv.Itoa(pid)
	statText, err := psField(pidText, "stat=")
	if err != nil {
		return ProcessIdentity{}, err
	}
	if statText == "" || strings.HasPrefix(statText, "Z") {
		return ProcessIdentity{}, fmt.Errorf("%w: pid %d", ErrProcessNotFound, pid)
	}
	lstart, err := psField(pidText, "lstart=")
	if err != nil {
		return ProcessIdentity{}, err
	}
	identity, err := psField(pidText, "uid=,ppid=")
	if err != nil {
		return ProcessIdentity{}, err
	}
	identityFields := strings.Fields(identity)
	if len(identityFields) < 2 {
		return ProcessIdentity{}, fmt.Errorf("inspect pid %d: malformed ps identity", pid)
	}
	uid, err := strconv.Atoi(identityFields[0])
	if err != nil {
		return ProcessIdentity{}, fmt.Errorf("inspect pid %d: malformed uid", pid)
	}
	ppid, err := strconv.Atoi(identityFields[1])
	if err != nil {
		return ProcessIdentity{}, fmt.Errorf("inspect pid %d: malformed ppid", pid)
	}
	executable, err := psField(pidText, "comm=")
	if err != nil {
		return ProcessIdentity{}, err
	}
	argsText, err := psField(pidText, "args=")
	if err != nil {
		return ProcessIdentity{}, err
	}
	startedAt := time.Time{}
	normalized := strings.Join(strings.Fields(lstart), " ")
	if parsed, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", normalized, time.Local); err == nil {
		startedAt = parsed.UTC()
	}
	return ProcessIdentity{
		PID:        pid,
		StartToken: normalized,
		StartedAt:  startedAt,
		Executable: executable,
		Arguments:  strings.Fields(argsText),
		UID:        uid,
		PPID:       ppid,
	}, nil
}

func psField(pid, field string) (string, error) {
	cmd := exec.Command("ps", "-p", pid, "-o", field)
	cmd.Env = psEnv()
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(out) == 0 {
			return "", fmt.Errorf("%w: pid %s", ErrProcessNotFound, pid)
		}
		return "", fmt.Errorf("inspect pid %s: %w", pid, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func psEnv() []string {
	env := []string{"LC_ALL=C", "LANG=C"}
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "PATH=") || strings.HasPrefix(entry, "HOME=") || strings.HasPrefix(entry, "TMPDIR=") {
			env = append(env, entry)
		}
	}
	return env
}
