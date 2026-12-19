//go:build darwin

package platform

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

type fakeDNSCommand struct {
	calls     [][]string
	responses map[string]string
	errs      map[string]error
}

func newFakeDNSCommand() *fakeDNSCommand {
	return &fakeDNSCommand{
		responses: make(map[string]string),
		errs:      make(map[string]error),
	}
}

func dnsCommandKey(name string, args ...string) string {
	return name + " " + strings.Join(args, " ")
}

func (f *fakeDNSCommand) run(_ context.Context, name string, args ...string) (string, error) {
	call := append([]string{name}, args...)
	f.calls = append(f.calls, call)
	key := dnsCommandKey(name, args...)
	if err, ok := f.errs[key]; ok {
		return "", err
	}
	output, ok := f.responses[key]
	if !ok {
		return "", fmt.Errorf("unexpected command %s", key)
	}
	return output, nil
}

func newFakeDarwinDNS() (*DarwinDNS, *fakeDNSCommand) {
	command := newFakeDNSCommand()
	return &DarwinDNS{Run: command.run}, command
}

func TestDarwinDNSResolveServiceExplicitAndAutomatic(t *testing.T) {
	dns, command := newFakeDarwinDNS()
	service, err := dns.ResolveService(context.Background(), "Thunderbolt Bridge")
	if err != nil {
		t.Fatalf("ResolveService(explicit) error = %v", err)
	}
	if service != "Thunderbolt Bridge" {
		t.Errorf("service = %q, want Thunderbolt Bridge", service)
	}
	if len(command.calls) != 0 {
		t.Errorf("explicit resolution ran commands: %#v", command.calls)
	}

	command.responses[dnsCommandKey(routeBinary, "-n", "get", "default")] = `   route to: default
destination: default
       mask: default
  interface: en0
`
	command.responses[dnsCommandKey(networksetupBinary, "-listnetworkserviceorder")] = `An asterisk (*) denotes that a network service is disabled.
(1) USB 10/100/1000 LAN
(Hardware Port: USB 10/100/1000 LAN, Device: en5)

(2) Thunderbolt Bridge
(Hardware Port: Thunderbolt Bridge, Device: bridge0)

(3) Wi-Fi
(Hardware Port: Wi-Fi, Device: en0)

`
	service, err = dns.ResolveService(context.Background(), "auto")
	if err != nil {
		t.Fatalf("ResolveService(auto) error = %v", err)
	}
	if service != "Wi-Fi" {
		t.Errorf("auto service = %q, want Wi-Fi", service)
	}
	if len(command.calls) != 2 {
		t.Errorf("commands = %#v, want route then networksetup", command.calls)
	}
}

func TestDarwinDNSAutoDetectionErrors(t *testing.T) {
	t.Run("no default route", func(t *testing.T) {
		dns, command := newFakeDarwinDNS()
		command.errs[dnsCommandKey(routeBinary, "-n", "get", "default")] = errors.New("no route")
		if _, err := dns.ResolveService(context.Background(), "auto"); err == nil {
			t.Fatal("ResolveService(auto) expected error")
		}
	})
	t.Run("unknown device", func(t *testing.T) {
		dns, command := newFakeDarwinDNS()
		command.responses[dnsCommandKey(routeBinary, "-n", "get", "default")] = "  interface: en9\n"
		command.responses[dnsCommandKey(networksetupBinary, "-listnetworkserviceorder")] = "(1) Wi-Fi\n(Hardware Port: Wi-Fi, Device: en0)\n"
		if _, err := dns.ResolveService(context.Background(), "auto"); err == nil || !strings.Contains(err.Error(), "en9") {
			t.Fatalf("ResolveService(auto) error = %v, want unknown device", err)
		}
	})
}

func TestDarwinDNSReadParsesAutomaticAndOrderedExplicitServers(t *testing.T) {
	dns, command := newFakeDarwinDNS()
	command.responses[dnsCommandKey(networksetupBinary, "-getdnsservers", "Wi-Fi")] = "There aren't any DNS Servers set on Wi-Fi.\n"
	config, err := dns.Read(context.Background(), "Wi-Fi")
	if err != nil {
		t.Fatalf("Read(automatic) error = %v", err)
	}
	if config.Mode != DNSModeAutomatic || len(config.Servers) != 0 {
		t.Errorf("automatic config = %#v", config)
	}

	command.responses[dnsCommandKey(networksetupBinary, "-getdnsservers", "Wi-Fi")] = "203.0.113.10\n203.0.113.20\n"
	config, err = dns.Read(context.Background(), "Wi-Fi")
	if err != nil {
		t.Fatalf("Read(explicit) error = %v", err)
	}
	if !reflect.DeepEqual(config, ExplicitDNS("203.0.113.10", "203.0.113.20")) {
		t.Errorf("explicit config = %#v", config)
	}

	command.responses[dnsCommandKey(networksetupBinary, "-getdnsservers", "Wi-Fi")] = "not-a-server\n"
	if _, err := dns.Read(context.Background(), "Wi-Fi"); err == nil {
		t.Fatal("Read(malformed) expected error")
	}

	command.errs[dnsCommandKey(networksetupBinary, "-getdnsservers", "Ghost")] = errors.New("exit status 4")
	if _, err := dns.Read(context.Background(), "Ghost"); err == nil {
		t.Fatal("Read(missing service) expected error")
	}
}

func TestDarwinDNSWriteUsesNetworksetupArguments(t *testing.T) {
	dns, command := newFakeDarwinDNS()
	command.responses[dnsCommandKey(networksetupBinary, "-setdnsservers", "Wi-Fi", "Empty")] = ""
	if err := dns.Write(context.Background(), "Wi-Fi", AutomaticDNS()); err != nil {
		t.Fatalf("Write(automatic) error = %v", err)
	}
	command.responses[dnsCommandKey(networksetupBinary, "-setdnsservers", "Wi-Fi", "203.0.113.10", "203.0.113.20")] = ""
	if err := dns.Write(context.Background(), "Wi-Fi", ExplicitDNS("203.0.113.10", "203.0.113.20")); err != nil {
		t.Fatalf("Write(explicit) error = %v", err)
	}
	wantCalls := [][]string{
		{networksetupBinary, "-setdnsservers", "Wi-Fi", "Empty"},
		{networksetupBinary, "-setdnsservers", "Wi-Fi", "203.0.113.10", "203.0.113.20"},
	}
	if !reflect.DeepEqual(command.calls, wantCalls) {
		t.Errorf("calls = %#v, want %#v", command.calls, wantCalls)
	}

	command.errs[dnsCommandKey(networksetupBinary, "-setdnsservers", "Wi-Fi", "Empty")] = errors.New("authorization required")
	if err := dns.Write(context.Background(), "Wi-Fi", AutomaticDNS()); err == nil || !strings.Contains(err.Error(), "authorization required") {
		t.Fatalf("Write(error) error = %v, want propagation", err)
	}

	before := len(command.calls)
	if err := dns.Write(context.Background(), "Wi-Fi", ExplicitDNS("bad-server")); err == nil {
		t.Fatal("Write(invalid server) expected error")
	}
	if len(command.calls) != before {
		t.Errorf("invalid Write ran command: %#v", command.calls[before:])
	}
	if err := dns.Write(context.Background(), "Wi-Fi", ExplicitDNS()); err == nil {
		t.Fatal("Write(empty explicit) expected error")
	}
}

func TestDarwinDNSWriteRetriesWithElevationOnAuthorizationFailure(t *testing.T) {
	run := newFakeDNSCommand()
	elevate := newFakeDNSCommand()
	key := dnsCommandKey(networksetupBinary, "-setdnsservers", "Wi-Fi", "198.18.0.2")
	run.errs[key] = errors.New("authorization required")
	elevate.responses[key] = ""
	dns := &DarwinDNS{Run: run.run, Elevate: elevate.run}
	if err := dns.Write(context.Background(), "Wi-Fi", ExplicitDNS("198.18.0.2")); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	want := []string{networksetupBinary, "-setdnsservers", "Wi-Fi", "198.18.0.2"}
	if len(run.calls) != 1 || len(elevate.calls) != 1 {
		t.Fatalf("unprivileged calls = %d, elevated calls = %d, want 1/1", len(run.calls), len(elevate.calls))
	}
	if !reflect.DeepEqual(elevate.calls[0], want) {
		t.Errorf("elevated call = %#v, want %#v", elevate.calls[0], want)
	}
}

func TestDarwinDNSWriteDoesNotElevateOtherFailures(t *testing.T) {
	run := newFakeDNSCommand()
	elevate := newFakeDNSCommand()
	key := dnsCommandKey(networksetupBinary, "-setdnsservers", "Wi-Fi", "Empty")
	run.errs[key] = errors.New("not a recognized network service")
	dns := &DarwinDNS{Run: run.run, Elevate: elevate.run}
	if err := dns.Write(context.Background(), "Wi-Fi", AutomaticDNS()); err == nil {
		t.Fatal("Write() expected error")
	}
	if len(elevate.calls) != 0 {
		t.Errorf("elevated calls = %#v, want none", elevate.calls)
	}
}

func TestDarwinDNSRealInactiveService(t *testing.T) {
	service := strings.TrimSpace(os.Getenv("MIO_TEST_DARWIN_DNS_SERVICE"))
	if service == "" {
		t.Skip("set MIO_TEST_DARWIN_DNS_SERVICE to an inactive network service for real networksetup checks")
	}
	ctx := context.Background()
	dns := NewDNS()
	if !dns.Supported() {
		t.Fatal("darwin DNS adapter reports unsupported")
	}
	original, err := dns.Read(ctx, service)
	if err != nil {
		t.Fatalf("read original DNS for %q: %v", service, err)
	}
	t.Cleanup(func() {
		_ = dns.Write(context.Background(), service, original)
	})
	applied := ExplicitDNS("198.18.0.53")
	if original.Equal(applied) {
		applied = ExplicitDNS("198.18.0.54")
	}
	if err := dns.Write(ctx, service, applied); err != nil {
		t.Fatalf("apply DNS for %q: %v", service, err)
	}
	got, err := dns.Read(ctx, service)
	if err != nil {
		t.Fatalf("read applied DNS for %q: %v", service, err)
	}
	if !got.Equal(applied) {
		t.Fatalf("applied DNS = %s, want %s", got, applied)
	}
	if err := dns.Write(ctx, service, original); err != nil {
		t.Fatalf("restore DNS for %q: %v", service, err)
	}
	restored, err := dns.Read(ctx, service)
	if err != nil {
		t.Fatalf("read restored DNS for %q: %v", service, err)
	}
	if !restored.Equal(original) {
		t.Fatalf("restored DNS = %s, want %s", restored, original)
	}
}
