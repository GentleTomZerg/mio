//go:build linux

package platform

import "context"

// LinuxDNS leaves system resolver settings untouched in v1.
type LinuxDNS struct{}

// NewDNS constructs the Linux no-op system DNS adapter.
func NewDNS() DNS {
	return LinuxDNS{}
}

// Supported reports that Linux v1 performs no system DNS writes.
func (LinuxDNS) Supported() bool { return false }

// ResolveService does not inspect services on Linux.
func (LinuxDNS) ResolveService(context.Context, string) (string, error) {
	return "", ErrDNSUnsupported
}

// Read performs no system access on Linux.
func (LinuxDNS) Read(context.Context, string) (DNSConfig, error) {
	return DNSConfig{}, ErrDNSUnsupported
}

// Write performs no system DNS writes on Linux.
func (LinuxDNS) Write(context.Context, string, DNSConfig) error {
	return ErrDNSUnsupported
}
