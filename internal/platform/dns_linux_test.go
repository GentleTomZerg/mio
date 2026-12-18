//go:build linux

package platform

import (
	"context"
	"errors"
	"testing"
)

func TestLinuxDNSPerformsNoSystemWrites(t *testing.T) {
	dns := NewDNS()
	if dns.Supported() {
		t.Fatal("LinuxDNS.Supported() = true, want false")
	}
	if _, err := dns.ResolveService(context.Background(), "auto"); !errors.Is(err, ErrDNSUnsupported) {
		t.Errorf("ResolveService error = %v, want ErrDNSUnsupported", err)
	}
	if _, err := dns.Read(context.Background(), "Wi-Fi"); !errors.Is(err, ErrDNSUnsupported) {
		t.Errorf("Read error = %v, want ErrDNSUnsupported", err)
	}
	if err := dns.Write(context.Background(), "Wi-Fi", ExplicitDNS("198.18.0.2")); !errors.Is(err, ErrDNSUnsupported) {
		t.Errorf("Write error = %v, want ErrDNSUnsupported", err)
	}
}
