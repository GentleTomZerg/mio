package app

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
)

func appDoctorCheckByName(t *testing.T, report DoctorReport, name string) DoctorCheck {
	t.Helper()
	for _, check := range report.Checks {
		if check.Name == name {
			return check
		}
	}
	t.Fatalf("doctor report missing check %q: %#v", name, report.Checks)
	return DoctorCheck{}
}

func saveDoctorDNSRecord(t *testing.T, f *appFixture, original platform.DNSConfig) {
	t.Helper()
	if err := state.SaveDNS(f.paths.StateDir, state.DNSRecord{
		Version:  state.Version,
		Service:  "Wi-Fi",
		Original: stateDNSValue(original),
		Applied:  stateDNSValue(platform.ExplicitDNS("198.18.0.2")),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorDNSInspectionIsReadOnly(t *testing.T) {
	original := platform.AutomaticDNS()
	t.Run("managed DNS consistent", func(t *testing.T) {
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": platform.ExplicitDNS("198.18.0.2")})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		f.prefs.Mihomo.Binary, _ = os.Executable()
		saveDoctorDNSRecord(t, f, original)
		before := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
		report := f.app().Doctor(context.Background())
		check := appDoctorCheckByName(t, report, "dns")
		if check.Status != "pass" || !strings.Contains(check.Detail, "Wi-Fi") {
			t.Errorf("dns check = %#v, want pass for managed Wi-Fi", check)
		}
		if len(dns.writes) != 0 || f.process.launchCalls != 0 || f.process.stopCalls != 0 || f.process.validateCalls != 0 {
			t.Errorf("doctor mutated external state: dnsWrites=%d validate=%d launch=%d stop=%d", len(dns.writes), f.process.validateCalls, f.process.launchCalls, f.process.stopCalls)
		}
		if after := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir); !reflect.DeepEqual(before, after) {
			t.Errorf("doctor mutated files:\nbefore=%#v\nafter=%#v", before, after)
		}
	})

	t.Run("external DNS change preserved", func(t *testing.T) {
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": platform.ExplicitDNS("192.0.2.53")})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		f.prefs.Mihomo.Binary, _ = os.Executable()
		saveDoctorDNSRecord(t, f, original)
		before := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir)
		report := f.app().Doctor(context.Background())
		check := appDoctorCheckByName(t, report, "dns")
		if check.Status != "warning" || !strings.Contains(check.Detail, "changed externally") || !strings.Contains(check.Guidance, "mio recover") {
			t.Errorf("dns check = %#v, want external-change warning with recovery guidance", check)
		}
		if len(dns.writes) != 0 {
			t.Errorf("doctor wrote DNS: %#v", dns.writes)
		}
		if after := snapshotTree(t, f.paths.StateDir, f.paths.ConfigDir); !reflect.DeepEqual(before, after) {
			t.Errorf("doctor mutated DNS evidence")
		}
	})

	t.Run("unreadable DNS evidence", func(t *testing.T) {
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": platform.ExplicitDNS("198.18.0.2")})
		dns.readErr["Wi-Fi"] = errors.New("not a recognized network service")
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		f.prefs.Mihomo.Binary, _ = os.Executable()
		saveDoctorDNSRecord(t, f, original)
		report := f.app().Doctor(context.Background())
		check := appDoctorCheckByName(t, report, "dns")
		if check.Status != "fail" || !strings.Contains(check.Detail, "ownership evidence retained") || !strings.Contains(check.Guidance, "mio recover") {
			t.Errorf("dns check = %#v, want failure with retained evidence guidance", check)
		}
		if len(dns.writes) != 0 {
			t.Errorf("doctor wrote DNS: %#v", dns.writes)
		}
		if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || !exists {
			t.Errorf("DNS evidence exists=%v err=%v, want retained", exists, err)
		}
	})

	t.Run("disabled management with leftover evidence", func(t *testing.T) {
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": platform.ExplicitDNS("198.18.0.2")})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		f.prefs.Mihomo.Binary, _ = os.Executable()
		f.prefs.DNS.Manage = false
		saveDoctorDNSRecord(t, f, original)
		report := f.app().Doctor(context.Background())
		check := appDoctorCheckByName(t, report, "dns")
		if check.Status != "warning" || !strings.Contains(check.Detail, "ownership evidence") || !strings.Contains(check.Guidance, "mio stop") {
			t.Errorf("dns check = %#v, want leftover evidence warning", check)
		}
		if len(dns.writes) != 0 {
			t.Errorf("disabled DNS doctor wrote DNS")
		}
	})
}

func TestDoctorDNSReportsRunningDeploymentMissingOwnership(t *testing.T) {
	dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{"Wi-Fi": platform.AutomaticDNS()})
	f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
	f.prefs.Mihomo.Binary, _ = os.Executable()
	generation := allocateDummyGeneration(t, f)
	inst := mihomo.Instance{
		PID:        53001,
		StartedAt:  time.Now().UTC(),
		StartToken: "running-token",
		Executable: "/stub/mihomo",
		Arguments:  []string{"-d", f.upstream, "-f", "/tmp/runtime.yaml"},
		UID:        os.Getuid(),
	}
	saveRecord(t, f, state.Record{
		Version:          state.Version,
		SelectedProvider: "work",
		Deployment:       &state.Deployment{Provider: "work", Generation: generation},
		Instance:         instanceToState(inst),
	})
	report := f.app().Doctor(context.Background())
	check := appDoctorCheckByName(t, report, "dns")
	if check.Status != "fail" || !strings.Contains(check.Detail, "no managed DNS ownership record") || !strings.Contains(check.Guidance, "mio restart") {
		t.Errorf("dns check = %#v, want failure for running deployment without ownership", check)
	}
	if len(dns.writes) != 0 {
		t.Errorf("doctor wrote DNS: %#v", dns.writes)
	}
}
