//go:build darwin

package platform

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os/exec"
	"strings"
)

const (
	networksetupBinary = "/usr/sbin/networksetup"
	routeBinary        = "/sbin/route"
)

// DarwinDNS manages macOS network service resolver settings through
// networksetup.
type DarwinDNS struct {
	Run     dnsCommandRunner
	Elevate dnsCommandRunner
}

// NewDNS constructs the macOS system DNS adapter.
func NewDNS() DNS {
	return &DarwinDNS{Run: runDNSCommand, Elevate: runElevatedDNSCommand}
}

func (d *DarwinDNS) runner() dnsCommandRunner {
	if d.Run != nil {
		return d.Run
	}
	return runDNSCommand
}

// Supported reports that macOS resolver management is available.
func (d *DarwinDNS) Supported() bool { return true }

// ResolveService returns the explicit network service or detects the primary
// active service from the default-route interface.
func (d *DarwinDNS) ResolveService(ctx context.Context, selection string) (string, error) {
	selection = strings.TrimSpace(selection)
	if selection != "" && !strings.EqualFold(selection, "auto") {
		return selection, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	routeOut, err := d.runner()(ctx, routeBinary, "-n", "get", "default")
	if err != nil {
		return "", fmt.Errorf("detect default-route interface: %w", err)
	}
	device, err := parseRouteDefaultInterface(routeOut)
	if err != nil {
		return "", err
	}
	orderOut, err := d.runner()(ctx, networksetupBinary, "-listnetworkserviceorder")
	if err != nil {
		return "", fmt.Errorf("list network service order: %w", err)
	}
	service, err := parseNetworkServiceOrder(orderOut, device)
	if err != nil {
		return "", err
	}
	return service, nil
}

// Read returns the current resolver configuration for one service.
func (d *DarwinDNS) Read(ctx context.Context, service string) (DNSConfig, error) {
	service = strings.TrimSpace(service)
	if service == "" {
		return DNSConfig{}, fmt.Errorf("read DNS: network service is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	out, err := d.runner()(ctx, networksetupBinary, "-getdnsservers", service)
	if err != nil {
		return DNSConfig{}, fmt.Errorf("read DNS servers for service %q: %w", service, err)
	}
	config, err := parseNetworksetupDNSOutput(out)
	if err != nil {
		return DNSConfig{}, fmt.Errorf("read DNS servers for service %q: %w", service, err)
	}
	return config, nil
}

// Write applies an automatic or explicit ordered resolver configuration.
func (d *DarwinDNS) Write(ctx context.Context, service string, config DNSConfig) error {
	service = strings.TrimSpace(service)
	if service == "" {
		return fmt.Errorf("apply DNS: network service is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	args := []string{"-setdnsservers", service}
	switch config.Mode {
	case DNSModeAutomatic:
		args = append(args, "Empty")
	case DNSModeExplicit:
		if len(config.Servers) == 0 {
			return fmt.Errorf("apply DNS for service %q: explicit mode requires at least one server", service)
		}
		for _, server := range config.Servers {
			server = strings.TrimSpace(server)
			if net.ParseIP(server) == nil {
				return fmt.Errorf("apply DNS for service %q: invalid server address %q", service, server)
			}
			args = append(args, server)
		}
	default:
		return fmt.Errorf("apply DNS for service %q: unknown mode %q", service, config.Mode)
	}
	if _, err := d.runner()(ctx, networksetupBinary, args...); err != nil {
		if d.Elevate != nil && isDNSAuthorizationError(err) {
			if _, elevateErr := d.Elevate(ctx, networksetupBinary, args...); elevateErr != nil {
				return fmt.Errorf("apply DNS for service %q with sudo: %w", service, elevateErr)
			}
			return nil
		}
		return fmt.Errorf("apply DNS for service %q: %w", service, err)
	}
	return nil
}

type dnsCommandRunner func(ctx context.Context, name string, args ...string) (string, error)

func runDNSCommand(ctx context.Context, name string, args ...string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, name, args...)
	return runDNSCommandWith(ctx, cmd, name, args)
}

func runElevatedDNSCommand(ctx context.Context, name string, args ...string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sudo := NewSudo()
	if err := sudo.Authenticate(ctx); err != nil {
		return "", err
	}
	cmd, err := sudo.Command(name, args...)
	if err != nil {
		return "", err
	}
	return runDNSCommandWith(ctx, cmd, name, args)
}

func runDNSCommandWith(_ context.Context, cmd *exec.Cmd, name string, args []string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdin = nil
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			return stdout.String(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, detail)
		}
		return stdout.String(), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}

func isDNSAuthorizationError(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	for _, marker := range []string{
		"authorization",
		"not authorized",
		"not authorised",
		"must be root",
		"must be run as root",
		"requires root",
		"administrator",
		"admin privileges",
		"permission denied",
		"operation not permitted",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func parseNetworksetupDNSOutput(output string) (DNSConfig, error) {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return AutomaticDNS(), nil
	}
	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "there aren't any dns servers set") || strings.Contains(lower, "there are no dns servers") {
		return AutomaticDNS(), nil
	}
	lines := strings.Split(trimmed, "\n")
	servers := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if net.ParseIP(line) == nil {
			return DNSConfig{}, fmt.Errorf("unexpected networksetup DNS output %q", line)
		}
		servers = append(servers, line)
	}
	if len(servers) == 0 {
		return AutomaticDNS(), nil
	}
	return DNSConfig{Mode: DNSModeExplicit, Servers: servers}, nil
}

func parseRouteDefaultInterface(output string) (string, error) {
	for _, line := range strings.Split(output, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(key) != "interface" {
			continue
		}
		iface := strings.TrimSpace(value)
		if iface != "" {
			return iface, nil
		}
	}
	return "", fmt.Errorf("default route has no interface")
}

func parseNetworkServiceOrder(output, device string) (string, error) {
	pendingService := ""
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || !strings.HasPrefix(line, "(") {
			continue
		}
		if strings.Contains(line, "Device:") {
			if pendingService != "" && deviceMatches(line, device) {
				return pendingService, nil
			}
			pendingService = ""
			continue
		}
		_, rest, ok := strings.Cut(line, ")")
		if !ok {
			continue
		}
		rest = strings.TrimSpace(rest)
		if rest != "" {
			pendingService = rest
		}
	}
	return "", fmt.Errorf("no network service uses device %q", device)
}

func deviceMatches(detail, device string) bool {
	_, value, ok := strings.Cut(detail, "Device:")
	if !ok {
		return false
	}
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return false
	}
	candidate := strings.Trim(fields[0], "),")
	return strings.EqualFold(candidate, device)
}
