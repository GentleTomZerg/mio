package platform

import (
	"errors"
	"os"
	"testing"
)

func TestInspectCurrentProcess(t *testing.T) {
	identity, err := Inspect(os.Getpid())
	if err != nil {
		t.Fatalf("Inspect(self) error = %v", err)
	}
	if identity.PID != os.Getpid() {
		t.Errorf("PID = %d, want %d", identity.PID, os.Getpid())
	}
	if identity.StartToken == "" {
		t.Error("StartToken is empty")
	}
	if identity.Executable == "" {
		t.Error("Executable is empty")
	}
	if len(identity.Arguments) == 0 {
		t.Error("Arguments is empty")
	}
	if identity.UID != os.Getuid() {
		t.Errorf("UID = %d, want %d", identity.UID, os.Getuid())
	}
	if identity.StartedAt.IsZero() {
		t.Error("StartedAt is zero")
	}
}

func TestInspectMissingProcess(t *testing.T) {
	_, err := Inspect(99999999)
	if err == nil {
		t.Fatal("Inspect(missing) expected error")
	}
	if !errors.Is(err, ErrProcessNotFound) {
		t.Errorf("error = %v, want ErrProcessNotFound", err)
	}
}
