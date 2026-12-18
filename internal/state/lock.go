package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// ErrLockBusy reports that another process holds the state mutation lock.
var ErrLockBusy = errors.New("state lock is busy")

// LockBusyError includes available holder metadata for contention reports.
type LockBusyError struct {
	Operation string
	PID       int
	Path      string
}

func (e *LockBusyError) Error() string {
	switch {
	case e.Operation != "" && e.PID > 0:
		return fmt.Sprintf("state lock is busy: held by operation %q (pid %d)", e.Operation, e.PID)
	case e.Operation != "":
		return fmt.Sprintf("state lock is busy: held by operation %q", e.Operation)
	case e.PID > 0:
		return fmt.Sprintf("state lock is busy: held by pid %d", e.PID)
	default:
		return "state lock is busy"
	}
}

func (e *LockBusyError) Unwrap() error { return ErrLockBusy }

// Lock is a held kernel lock on mio.lock.
type Lock struct {
	file      *os.File
	path      string
	operation string
}

type lockInfo struct {
	Operation string `json:"operation"`
	PID       int    `json:"pid"`
}

// AcquireLock takes a nonblocking exclusive kernel lock for one mutation.
func AcquireLock(stateDir, operation string) (*Lock, error) {
	if stateDir == "" {
		return nil, fmt.Errorf("acquire state lock: state directory is empty")
	}
	if err := EnsurePrivateDir(stateDir); err != nil {
		return nil, err
	}
	path := filepath.Join(stateDir, "mio.lock")
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open state lock %s: %w", path, err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("set state lock permissions %s: %w", path, err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			info := readLockInfo(file)
			_ = file.Close()
			return nil, &LockBusyError{Operation: info.Operation, PID: info.PID, Path: path}
		}
		_ = file.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}

	meta, err := json.Marshal(lockInfo{Operation: operation, PID: os.Getpid()})
	if err != nil {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
		return nil, fmt.Errorf("encode lock metadata: %w", err)
	}
	meta = append(meta, '\n')
	if err := file.Truncate(0); err != nil {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
		return nil, fmt.Errorf("write lock metadata %s: %w", path, err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
		return nil, fmt.Errorf("write lock metadata %s: %w", path, err)
	}
	if _, err := file.Write(meta); err != nil {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
		return nil, fmt.Errorf("write lock metadata %s: %w", path, err)
	}
	return &Lock{file: file, path: path, operation: operation}, nil
}

func readLockInfo(file *os.File) lockInfo {
	var info lockInfo
	for attempt := 0; attempt < 3; attempt++ {
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return info
		}
		data, err := io.ReadAll(io.LimitReader(file, 4096))
		if err != nil {
			return info
		}
		text := strings.TrimSpace(string(data))
		if text == "" {
			continue
		}
		if err := json.Unmarshal([]byte(text), &info); err == nil {
			return info
		}
		info = parseLockText(text)
		return info
	}
	return info
}

func parseLockText(text string) lockInfo {
	var info lockInfo
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ',' || r == ';'
	})
	for _, field := range fields {
		field = strings.TrimSpace(field)
		key, value, found := strings.Cut(field, "=")
		if !found {
			key, value, found = strings.Cut(field, ":")
		}
		if !found {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		switch key {
		case "operation", "op":
			info.Operation = value
		case "pid":
			if pid, err := strconv.Atoi(value); err == nil {
				info.PID = pid
			}
		}
	}
	return info
}

// Release unlocks mio.lock. It is safe to call more than once.
func (l *Lock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	unlockErr := syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	closeErr := l.file.Close()
	l.file = nil
	if unlockErr != nil {
		return fmt.Errorf("unlock %s: %w", l.path, unlockErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close %s: %w", l.path, closeErr)
	}
	return nil
}
