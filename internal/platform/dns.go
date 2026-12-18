package platform

import (
	"context"
	"errors"
	"strings"
)

// ErrDNSUnsupported reports that system DNS management is unavailable on the
// current platform.
var ErrDNSUnsupported = errors.New("managed system DNS is not supported on this platform")

// DNSMode describes how a network service obtains DNS servers.
type DNSMode string

const (
	// DNSModeAutomatic leaves resolver selection to the system.
	DNSModeAutomatic DNSMode = "automatic"
	// DNSModeExplicit configures an ordered list of resolver addresses.
	DNSModeExplicit DNSMode = "explicit"
)

// DNSConfig is the observed or intended resolver setting for one service.
type DNSConfig struct {
	Mode    DNSMode
	Servers []string
}

// AutomaticDNS returns an automatic resolver configuration.
func AutomaticDNS() DNSConfig {
	return DNSConfig{Mode: DNSModeAutomatic}
}

// ExplicitDNS returns an explicit ordered resolver configuration.
func ExplicitDNS(servers ...string) DNSConfig {
	return DNSConfig{Mode: DNSModeExplicit, Servers: append([]string(nil), servers...)}
}

// Clone returns a copy that does not share the servers slice.
func (c DNSConfig) Clone() DNSConfig {
	return DNSConfig{Mode: c.Mode, Servers: append([]string(nil), c.Servers...)}
}

// Equal compares two resolver configurations, including explicit server order.
func (c DNSConfig) Equal(other DNSConfig) bool {
	if c.Mode != other.Mode {
		return false
	}
	if c.Mode == DNSModeAutomatic {
		return true
	}
	if len(c.Servers) != len(other.Servers) {
		return false
	}
	for i := range c.Servers {
		if c.Servers[i] != other.Servers[i] {
			return false
		}
	}
	return true
}

// String renders the configuration for diagnostics without secrets.
func (c DNSConfig) String() string {
	if c.Mode == DNSModeAutomatic {
		return "automatic"
	}
	return "explicit [" + strings.Join(c.Servers, ", ") + "]"
}

// DNS is the platform adapter for system resolver ownership.
type DNS interface {
	Supported() bool
	ResolveService(ctx context.Context, selection string) (string, error)
	Read(ctx context.Context, service string) (DNSConfig, error)
	Write(ctx context.Context, service string, config DNSConfig) error
}
