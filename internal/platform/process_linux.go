//go:build linux

package platform

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Inspect reads launch identity evidence from procfs.
func Inspect(pid int) (ProcessIdentity, error) {
	if pid <= 0 {
		return ProcessIdentity{}, fmt.Errorf("%w: invalid pid %d", ErrProcessNotFound, pid)
	}
	statPath := filepath.Join("/proc", strconv.Itoa(pid), "stat")
	data, err := os.ReadFile(statPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return ProcessIdentity{}, fmt.Errorf("%w: pid %d", ErrProcessNotFound, pid)
		}
		return ProcessIdentity{}, fmt.Errorf("read %s: %w", statPath, err)
	}
	text := string(data)
	open := strings.IndexByte(text, '(')
	close := strings.LastIndexByte(text, ')')
	if open < 0 || close < open || close+2 > len(text) {
		return ProcessIdentity{}, fmt.Errorf("parse %s: malformed stat", statPath)
	}
	fields := strings.Fields(text[close+2:])
	if len(fields) < 20 {
		return ProcessIdentity{}, fmt.Errorf("parse %s: short stat", statPath)
	}
	state := fields[0]
	if state == "Z" || state == "X" || state == "x" {
		return ProcessIdentity{}, fmt.Errorf("%w: pid %d exited", ErrProcessNotFound, pid)
	}
	ppid, _ := strconv.Atoi(fields[1])
	startTicks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return ProcessIdentity{}, fmt.Errorf("parse %s: start time: %w", statPath, err)
	}
	startedAt := startTimeFromTicks(startTicks)

	cmdlinePath := filepath.Join("/proc", strconv.Itoa(pid), "cmdline")
	cmdline, err := os.ReadFile(cmdlinePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return ProcessIdentity{}, fmt.Errorf("%w: pid %d", ErrProcessNotFound, pid)
		}
		return ProcessIdentity{}, fmt.Errorf("read %s: %w", cmdlinePath, err)
	}
	parts := bytes.Split(cmdline, []byte{0})
	arguments := make([]string, 0, len(parts))
	for _, part := range parts {
		if len(part) == 0 {
			continue
		}
		arguments = append(arguments, string(part))
	}

	executable, readErr := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "exe"))
	executable = strings.TrimSuffix(executable, " (deleted)")
	if readErr != nil || executable == "" {
		// Unprivileged inspection of a root-owned process may be denied
		// /proc/<pid>/exe. Launch always passes an absolute argv[0].
		if len(arguments) > 0 && filepath.IsAbs(arguments[0]) {
			executable = arguments[0]
		}
	}

	uid := -1
	if info, err := os.Stat(filepath.Join("/proc", strconv.Itoa(pid))); err == nil {
		if stat, ok := info.Sys().(*syscall.Stat_t); ok {
			uid = int(stat.Uid)
		}
	} else if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return ProcessIdentity{}, fmt.Errorf("%w: pid %d", ErrProcessNotFound, pid)
	}

	return ProcessIdentity{
		PID:        pid,
		StartToken: fields[19],
		StartedAt:  startedAt,
		Executable: executable,
		Arguments:  arguments,
		UID:        uid,
		PPID:       ppid,
	}, nil
}

func startTimeFromTicks(ticks uint64) time.Time {
	bootTime := time.Time{}
	if data, err := os.ReadFile("/proc/stat"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if !strings.HasPrefix(line, "btime ") {
				continue
			}
			seconds, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "btime ")), 10, 64)
			if err == nil {
				bootTime = time.Unix(seconds, 0)
			}
			break
		}
	}
	if bootTime.IsZero() {
		return time.Time{}
	}
	return bootTime.UTC().Add(time.Duration(ticks) * (time.Second / 100))
}
