package app

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
)

type fakeDNSWrite struct {
	service string
	config  platform.DNSConfig
}

type fakeDNS struct {
	supported     bool
	primary       string
	values        map[string]platform.DNSConfig
	resolveErr    error
	readErr       map[string]error
	writeErr      error
	ignoreWrites  bool
	writeOverride *platform.DNSConfig
	beforeWrite   func(service string, config platform.DNSConfig)
	resolveCalls  int
	readCalls     int
	writes        []fakeDNSWrite
}

func newFakeDNS(primary string, values map[string]platform.DNSConfig) *fakeDNS {
	return &fakeDNS{
		supported: true,
		primary:   primary,
		values:    values,
		readErr:   make(map[string]error),
	}
}

func (d *fakeDNS) Supported() bool { return d.supported }

func (d *fakeDNS) ResolveService(_ context.Context, selection string) (string, error) {
	d.resolveCalls++
	if d.resolveErr != nil {
		return "", d.resolveErr
	}
	selection = strings.TrimSpace(selection)
	if selection != "" && !strings.EqualFold(selection, "auto") {
		return selection, nil
	}
	return d.primary, nil
}

func (d *fakeDNS) Read(_ context.Context, service string) (platform.DNSConfig, error) {
	d.readCalls++
	if err := d.readErr[service]; err != nil {
		return platform.DNSConfig{}, err
	}
	value, ok := d.values[service]
	if !ok {
		return platform.DNSConfig{}, errors.New("not a recognized network service")
	}
	return value.Clone(), nil
}

func (d *fakeDNS) Write(_ context.Context, service string, config platform.DNSConfig) error {
	if d.beforeWrite != nil {
		d.beforeWrite(service, config)
	}
	d.writes = append(d.writes, fakeDNSWrite{service: service, config: config.Clone()})
	if d.writeErr != nil {
		return d.writeErr
	}
	if d.ignoreWrites {
		return nil
	}
	if d.writeOverride != nil {
		d.values[service] = d.writeOverride.Clone()
		return nil
	}
	d.values[service] = config.Clone()
	return nil
}

const appDNSProviderYAML = `
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
`

func newDNSAppFixture(t *testing.T, dns *fakeDNS, service, server string) *appFixture {
	t.Helper()
	f := newAppFixture(t, appDNSProviderYAML, appBaseYAML)
	f.prefs.DNS = config.DNSPreferences{Manage: true, NetworkService: service, Server: server}
	f.dns = dns
	if err := state.Save(f.paths.StateDir, state.Record{Version: state.Version, SelectedProvider: "work"}); err != nil {
		t.Fatal(err)
	}
	return f
}

func dnsRecordFromDisk(t *testing.T, f *appFixture) state.DNSRecord {
	t.Helper()
	record, exists, err := state.LoadDNS(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Fatal("dns.json does not exist")
	}
	return record
}

func assertDNSValue(t *testing.T, got platform.DNSConfig, want platform.DNSConfig) {
	t.Helper()
	if !got.Equal(want) {
		t.Errorf("DNS config = %s, want %s", got, want)
	}
}

func TestStartCapturesPersistsAndAppliesManagedDNS(t *testing.T) {
	t.Run("explicit service", func(t *testing.T) {
		original := platform.ExplicitDNS("203.0.113.10", "203.0.113.20")
		other := platform.ExplicitDNS("192.0.2.53")
		dns := newFakeDNS("Thunderbolt Bridge", map[string]platform.DNSConfig{
			"Thunderbolt Bridge": original,
			"Wi-Fi":              other,
		})
		f := newDNSAppFixture(t, dns, "Thunderbolt Bridge", "198.18.0.2")
		dns.beforeWrite = func(service string, config platform.DNSConfig) {
			if service != "Thunderbolt Bridge" {
				t.Errorf("write service = %q", service)
			}
			record := dnsRecordFromDisk(t, f)
			if record.Service != "Thunderbolt Bridge" {
				t.Errorf("persisted service = %q", record.Service)
			}
			if record.Original.Mode != string(platform.DNSModeExplicit) || !reflect.DeepEqual(record.Original.Servers, []string{"203.0.113.10", "203.0.113.20"}) {
				t.Errorf("persisted original = %#v, want ordered explicit servers", record.Original)
			}
			if record.Applied.Mode != string(platform.DNSModeExplicit) || !reflect.DeepEqual(record.Applied.Servers, []string{"198.18.0.2"}) {
				t.Errorf("persisted applied = %#v", record.Applied)
			}
		}

		result, err := f.app().StartDetailed(context.Background(), StartOptions{})
		if err != nil {
			t.Fatalf("StartDetailed() error = %v", err)
		}
		if len(dns.writes) != 1 {
			t.Fatalf("DNS writes = %#v, want 1", dns.writes)
		}
		assertDNSValue(t, dns.values["Thunderbolt Bridge"], platform.ExplicitDNS("198.18.0.2"))
		assertDNSValue(t, dns.values["Wi-Fi"], other)
		record := dnsRecordFromDisk(t, f)
		if record.Service != "Thunderbolt Bridge" {
			t.Errorf("record service = %q", record.Service)
		}
		foundPass := false
		for _, check := range result.Checks {
			if check.Name == "dns" && check.Status == health.StatusPass {
				foundPass = true
			}
		}
		if !foundPass {
			t.Errorf("result checks = %#v, want passing dns check", result.Checks)
		}
	})

	t.Run("automatic primary service", func(t *testing.T) {
		other := platform.ExplicitDNS("192.0.2.53")
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
			"Wi-Fi":              platform.AutomaticDNS(),
			"Thunderbolt Bridge": other,
		})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		dns.beforeWrite = func(service string, config platform.DNSConfig) {
			record := dnsRecordFromDisk(t, f)
			if record.Service != "Wi-Fi" || record.Original.Mode != string(platform.DNSModeAutomatic) {
				t.Errorf("persisted record before write = %#v, want automatic Wi-Fi original", record)
			}
		}
		if _, err := f.app().StartDetailed(context.Background(), StartOptions{}); err != nil {
			t.Fatalf("StartDetailed() error = %v", err)
		}
		record := dnsRecordFromDisk(t, f)
		if record.Service != "Wi-Fi" || record.Original.Mode != string(platform.DNSModeAutomatic) {
			t.Errorf("record = %#v, want Wi-Fi automatic original", record)
		}
		assertDNSValue(t, dns.values["Wi-Fi"], platform.ExplicitDNS("198.18.0.2"))
		assertDNSValue(t, dns.values["Thunderbolt Bridge"], other)
	})
}

func TestStartFailsCriticalChecksWhenManagedDNSDoesNotMatchExpectation(t *testing.T) {
	t.Run("verification fails after apply", func(t *testing.T) {
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
			"Wi-Fi": platform.ExplicitDNS("203.0.113.10"),
		})
		dns.ignoreWrites = true
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		_, err := f.app().StartDetailed(context.Background(), StartOptions{})
		if err == nil || !strings.Contains(err.Error(), "managed DNS verification failed") {
			t.Fatalf("StartDetailed() error = %v, want DNS verification failure", err)
		}
		if f.process.stopCalls != 1 {
			t.Errorf("process stop calls = %d, want 1", f.process.stopCalls)
		}
		record, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if record.Deployment != nil || record.Instance != nil {
			t.Errorf("failed start committed state: %#v", record)
		}
		if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
			t.Errorf("DNS record after cleanup exists=%v err=%v, want cleared", exists, err)
		}
		if _, err := os.Stat(f.paths.StateDir + "/pending.json"); !os.IsNotExist(err) {
			t.Errorf("pending.json exists after failed start: %v", err)
		}
	})

	t.Run("status and noop start report mismatch", func(t *testing.T) {
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
			"Wi-Fi": platform.AutomaticDNS(),
		})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		a := f.app()
		if _, err := a.StartDetailed(context.Background(), StartOptions{}); err != nil {
			t.Fatalf("StartDetailed() error = %v", err)
		}
		dns.values["Wi-Fi"] = platform.ExplicitDNS("192.0.2.53")

		status, err := a.Status(context.Background())
		if err != nil {
			t.Fatalf("Status() error = %v", err)
		}
		if !status.Running || status.Healthy {
			t.Errorf("status running=%v healthy=%v, want running unhealthy", status.Running, status.Healthy)
		}
		dnsFailed := false
		for _, check := range status.Checks {
			if check.Name == "dns" && check.Status == health.StatusFail && strings.Contains(check.Detail, "192.0.2.53") {
				dnsFailed = true
			}
		}
		if !dnsFailed {
			t.Errorf("status checks = %#v, want failing dns check", status.Checks)
		}
		if _, err := a.StartDetailed(context.Background(), StartOptions{}); err == nil || !strings.Contains(err.Error(), "dns") {
			t.Errorf("no-op StartDetailed() error = %v, want dns failure", err)
		}
	})
}

func TestStopRestoresOnlyRecordedServiceAndVerifies(t *testing.T) {
	t.Run("explicit ordered original", func(t *testing.T) {
		original := platform.ExplicitDNS("203.0.113.10", "203.0.113.20")
		other := platform.ExplicitDNS("192.0.2.53")
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
			"Wi-Fi":              original,
			"Thunderbolt Bridge": other,
		})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		a := f.app()
		if _, err := a.StartDetailed(context.Background(), StartOptions{}); err != nil {
			t.Fatalf("StartDetailed() error = %v", err)
		}
		result, err := a.StopDetailed(context.Background())
		if err != nil {
			t.Fatalf("StopDetailed() error = %v", err)
		}
		if len(result.Warnings) != 0 {
			t.Errorf("stop warnings = %#v, want none", result.Warnings)
		}
		assertDNSValue(t, dns.values["Wi-Fi"], original)
		assertDNSValue(t, dns.values["Thunderbolt Bridge"], other)
		if len(dns.writes) != 2 {
			t.Fatalf("DNS writes = %#v, want apply then restore", dns.writes)
		}
		assertDNSValue(t, dns.writes[1].config, original)
		if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
			t.Errorf("dns.json exists=%v err=%v after stop, want cleared", exists, err)
		}
	})

	t.Run("automatic original", func(t *testing.T) {
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
			"Wi-Fi": platform.AutomaticDNS(),
		})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		a := f.app()
		if _, err := a.StartDetailed(context.Background(), StartOptions{}); err != nil {
			t.Fatalf("StartDetailed() error = %v", err)
		}
		if _, err := a.StopDetailed(context.Background()); err != nil {
			t.Fatalf("StopDetailed() error = %v", err)
		}
		assertDNSValue(t, dns.values["Wi-Fi"], platform.AutomaticDNS())
		assertDNSValue(t, dns.writes[1].config, platform.AutomaticDNS())
	})

	t.Run("already restored clears cleanly", func(t *testing.T) {
		original := platform.ExplicitDNS("203.0.113.10")
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
			"Wi-Fi": original,
		})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		a := f.app()
		if _, err := a.StartDetailed(context.Background(), StartOptions{}); err != nil {
			t.Fatalf("StartDetailed() error = %v", err)
		}
		dns.values["Wi-Fi"] = original.Clone()
		dns.writes = nil
		result, err := a.StopDetailed(context.Background())
		if err != nil {
			t.Fatalf("StopDetailed() error = %v", err)
		}
		if len(result.Warnings) != 0 || len(dns.writes) != 0 {
			t.Errorf("already restored stop warnings=%#v writes=%#v, want clean no-op", result.Warnings, dns.writes)
		}
		if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
			t.Errorf("dns.json exists=%v err=%v, want cleared", exists, err)
		}
	})

	t.Run("verification failure retains evidence", func(t *testing.T) {
		original := platform.ExplicitDNS("203.0.113.10")
		wrong := platform.ExplicitDNS("203.0.113.99")
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
			"Wi-Fi": original,
		})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		a := f.app()
		if _, err := a.StartDetailed(context.Background(), StartOptions{}); err != nil {
			t.Fatalf("StartDetailed() error = %v", err)
		}
		dns.writeOverride = &wrong
		if _, err := a.StopDetailed(context.Background()); err == nil || !strings.Contains(err.Error(), "restored DNS verification failed") {
			t.Fatalf("StopDetailed() error = %v, want restore verification failure", err)
		}
		record, exists, err := state.LoadDNS(f.paths.StateDir)
		if err != nil || !exists {
			t.Fatalf("DNS evidence after failed restore exists=%v err=%v, want retained", exists, err)
		}
		if record.Service != "Wi-Fi" {
			t.Errorf("retained DNS record = %#v", record)
		}
	})
}

func TestStopPreservesExternalDNSChangeWithWarning(t *testing.T) {
	dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
		"Wi-Fi": platform.ExplicitDNS("203.0.113.10"),
	})
	f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
	a := f.app()
	if _, err := a.StartDetailed(context.Background(), StartOptions{}); err != nil {
		t.Fatalf("StartDetailed() error = %v", err)
	}
	external := platform.ExplicitDNS("192.0.2.53")
	dns.values["Wi-Fi"] = external
	writesBefore := len(dns.writes)

	result, err := a.StopDetailed(context.Background())
	if err != nil {
		t.Fatalf("StopDetailed() error = %v", err)
	}
	if len(dns.writes) != writesBefore {
		t.Errorf("stop overwrote external DNS: writes = %#v", dns.writes[writesBefore:])
	}
	assertDNSValue(t, dns.values["Wi-Fi"], external)
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "externally") || !strings.Contains(result.Warnings[0], "192.0.2.53") {
		t.Errorf("stop warnings = %#v, want external-preservation warning", result.Warnings)
	}
	if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
		t.Errorf("dns.json exists=%v err=%v after external preservation, want cleared", exists, err)
	}
}

func TestDNSReconciliationRetainsEvidenceWhenSettingsUndeterminable(t *testing.T) {
	dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
		"Wi-Fi": platform.ExplicitDNS("203.0.113.10"),
	})
	f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
	a := f.app()
	if _, err := a.StartDetailed(context.Background(), StartOptions{}); err != nil {
		t.Fatalf("StartDetailed() error = %v", err)
	}
	dns.readErr["Wi-Fi"] = errors.New("not a recognized network service")

	if _, err := a.StopDetailed(context.Background()); err == nil || !strings.Contains(err.Error(), "ownership evidence retained") {
		t.Fatalf("StopDetailed() error = %v, want retained ownership evidence", err)
	}
	if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || !exists {
		t.Fatalf("dns.json exists=%v err=%v, want retained", exists, err)
	}

	delete(dns.readErr, "Wi-Fi")
	if _, err := a.StopDetailed(context.Background()); err != nil {
		t.Fatalf("retry StopDetailed() error = %v", err)
	}
	assertDNSValue(t, dns.values["Wi-Fi"], platform.ExplicitDNS("203.0.113.10"))
	if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
		t.Errorf("dns.json exists=%v err=%v after retry, want cleared", exists, err)
	}
}

func TestOriginalDNSSnapshotRetainedAcrossRestartsForSameService(t *testing.T) {
	dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
		"Wi-Fi": platform.AutomaticDNS(),
	})
	f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
	a := f.app()
	if _, err := a.StartDetailed(context.Background(), StartOptions{}); err != nil {
		t.Fatalf("first StartDetailed() error = %v", err)
	}
	// Simulate a restart with the previous process gone while DNS ownership
	// evidence remains on disk.
	record, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	record.Instance = nil
	if err := state.Save(f.paths.StateDir, record); err != nil {
		t.Fatal(err)
	}
	f.process.launched = map[string]mihomo.Instance{}
	dns.writes = nil

	result, err := a.StartDetailed(context.Background(), StartOptions{})
	if err != nil {
		t.Fatalf("second StartDetailed() error = %v", err)
	}
	if len(dns.writes) != 0 {
		t.Errorf("restart rewrote already-applied DNS: %#v", dns.writes)
	}
	dnsRecord := dnsRecordFromDisk(t, f)
	if dnsRecord.Original.Mode != string(platform.DNSModeAutomatic) {
		t.Errorf("restart replaced original snapshot with %#v, want automatic", dnsRecord.Original)
	}
	if len(result.Warnings) != 0 {
		t.Errorf("restart warnings = %#v", result.Warnings)
	}

	if _, err := a.StopDetailed(context.Background()); err != nil {
		t.Fatalf("StopDetailed() error = %v", err)
	}
	assertDNSValue(t, dns.values["Wi-Fi"], platform.AutomaticDNS())
}

func TestChangedServiceReconcilesOldRecordBeforeManagingAnother(t *testing.T) {
	t.Run("old value restored", func(t *testing.T) {
		otherOriginal := platform.ExplicitDNS("203.0.113.10")
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
			"Wi-Fi":              platform.AutomaticDNS(),
			"Thunderbolt Bridge": otherOriginal,
		})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		a := f.app()
		if _, err := a.StartDetailed(context.Background(), StartOptions{}); err != nil {
			t.Fatalf("first StartDetailed() error = %v", err)
		}
		record, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		record.Instance = nil
		if err := state.Save(f.paths.StateDir, record); err != nil {
			t.Fatal(err)
		}
		f.process.launched = map[string]mihomo.Instance{}
		dns.primary = "Thunderbolt Bridge"
		dns.writes = nil

		if _, err := a.StartDetailed(context.Background(), StartOptions{}); err != nil {
			t.Fatalf("second StartDetailed() error = %v", err)
		}
		assertDNSValue(t, dns.values["Wi-Fi"], platform.AutomaticDNS())
		assertDNSValue(t, dns.values["Thunderbolt Bridge"], platform.ExplicitDNS("198.18.0.2"))
		if len(dns.writes) != 2 {
			t.Fatalf("service-change writes = %#v, want old restore then new apply", dns.writes)
		}
		if dns.writes[0].service != "Wi-Fi" || dns.writes[1].service != "Thunderbolt Bridge" {
			t.Errorf("write order = %#v, want Wi-Fi restore before Thunderbolt Bridge apply", dns.writes)
		}
		recordDNS := dnsRecordFromDisk(t, f)
		if recordDNS.Service != "Thunderbolt Bridge" || !reflect.DeepEqual(recordDNS.Original.Servers, []string{"203.0.113.10"}) {
			t.Errorf("new DNS record = %#v", recordDNS)
		}
	})

	t.Run("old external change preserved with warning", func(t *testing.T) {
		dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
			"Wi-Fi":              platform.AutomaticDNS(),
			"Thunderbolt Bridge": platform.AutomaticDNS(),
		})
		f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
		a := f.app()
		if _, err := a.StartDetailed(context.Background(), StartOptions{}); err != nil {
			t.Fatalf("first StartDetailed() error = %v", err)
		}
		record, err := state.Load(f.paths.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		record.Instance = nil
		if err := state.Save(f.paths.StateDir, record); err != nil {
			t.Fatal(err)
		}
		f.process.launched = map[string]mihomo.Instance{}
		external := platform.ExplicitDNS("192.0.2.53")
		dns.values["Wi-Fi"] = external
		dns.primary = "Thunderbolt Bridge"

		result, err := a.StartDetailed(context.Background(), StartOptions{})
		if err != nil {
			t.Fatalf("second StartDetailed() error = %v", err)
		}
		assertDNSValue(t, dns.values["Wi-Fi"], external)
		foundWarning := false
		for _, warning := range result.Warnings {
			if strings.Contains(warning, "externally") && strings.Contains(warning, "Wi-Fi") {
				foundWarning = true
			}
		}
		if !foundWarning {
			t.Errorf("warnings = %#v, want external-change warning", result.Warnings)
		}
	})
}

func TestStopReconcilesDNSAfterInterruptedOperationAndExitedProcess(t *testing.T) {
	dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
		"Wi-Fi": platform.AutomaticDNS(),
	})
	f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
	a := f.app()
	result, err := a.StartDetailed(context.Background(), StartOptions{})
	if err != nil {
		t.Fatalf("StartDetailed() error = %v", err)
	}
	record, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	pending := state.Pending{
		Version:   state.Version,
		Operation: "start",
		Phase:     "activating",
		Candidate: result.Generation,
		Instance:  record.Instance,
	}
	if err := state.SavePending(f.paths.StateDir, pending); err != nil {
		t.Fatal(err)
	}
	f.process.checkErr = mihomo.ErrProcessExited

	stopResult, err := a.StopDetailed(context.Background())
	if err != nil {
		t.Fatalf("StopDetailed() error = %v", err)
	}
	if !stopResult.AlreadyStopped {
		t.Errorf("stop result = %#v, want already stopped after exited process", stopResult)
	}
	assertDNSValue(t, dns.values["Wi-Fi"], platform.AutomaticDNS())
	if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
		t.Errorf("dns.json exists=%v err=%v, want cleared", exists, err)
	}
	if _, exists, err := state.LoadPending(f.paths.StateDir); err != nil || exists {
		t.Errorf("pending.json exists=%v err=%v, want cleared", exists, err)
	}
	updated, err := state.Load(f.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Instance != nil {
		t.Errorf("instance = %#v, want reconciled nil", updated.Instance)
	}
}

func TestUnsupportedDNSPlatformPerformsNoWrites(t *testing.T) {
	dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
		"Wi-Fi": platform.AutomaticDNS(),
	})
	dns.supported = false
	f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
	a := f.app()
	result, err := a.StartDetailed(context.Background(), StartOptions{})
	if err != nil {
		t.Fatalf("StartDetailed() error = %v", err)
	}
	if dns.resolveCalls != 0 || dns.readCalls != 0 || len(dns.writes) != 0 {
		t.Errorf("unsupported DNS platform was touched: resolve=%d read=%d writes=%#v", dns.resolveCalls, dns.readCalls, dns.writes)
	}
	if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
		t.Errorf("dns.json exists=%v err=%v, want none", exists, err)
	}
	dnsInfo := false
	for _, check := range result.Checks {
		if check.Name == "dns" && check.Status == health.StatusInfo && strings.Contains(check.Detail, "not supported") {
			dnsInfo = true
		}
	}
	if !dnsInfo {
		t.Errorf("checks = %#v, want informational unsupported DNS check", result.Checks)
	}
	if _, err := a.StopDetailed(context.Background()); err != nil {
		t.Fatalf("StopDetailed() error = %v", err)
	}
	if dns.resolveCalls != 0 || dns.readCalls != 0 || len(dns.writes) != 0 {
		t.Errorf("stop touched unsupported DNS platform: resolve=%d read=%d writes=%#v", dns.resolveCalls, dns.readCalls, dns.writes)
	}
}

func TestFailedActivationRestoresRetainedDNSOwnership(t *testing.T) {
	applied := platform.ExplicitDNS("198.18.0.2")
	dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
		"Wi-Fi": applied,
	})
	f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
	if err := state.SaveDNS(f.paths.StateDir, state.DNSRecord{
		Version:  state.Version,
		Service:  "Wi-Fi",
		Original: state.DNSValue{Mode: string(platform.DNSModeAutomatic)},
		Applied:  state.DNSValue{Mode: string(platform.DNSModeExplicit), Servers: []string{"198.18.0.2"}},
	}); err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.HealthCheck = func(context.Context, health.Target) health.Result {
		return health.Result{Checks: []health.CheckResult{
			{Name: "process", Status: health.StatusPass, Detail: "owned process alive"},
			{Name: "controller", Status: health.StatusFail, Detail: "controller unavailable"},
		}}
	}
	if _, err := a.StartDetailed(context.Background(), StartOptions{}); err == nil || !strings.Contains(err.Error(), "controller unavailable") {
		t.Fatalf("StartDetailed() error = %v, want controller failure", err)
	}
	assertDNSValue(t, dns.values["Wi-Fi"], platform.AutomaticDNS())
	if _, exists, err := state.LoadDNS(f.paths.StateDir); err != nil || exists {
		t.Errorf("dns.json exists=%v err=%v after failed activation, want cleared", exists, err)
	}
	if f.process.stopCalls != 1 {
		t.Errorf("process stop calls = %d, want 1", f.process.stopCalls)
	}
}

func TestDisabledDNSReportsLeftoverOwnershipEvidence(t *testing.T) {
	dns := newFakeDNS("Wi-Fi", map[string]platform.DNSConfig{
		"Wi-Fi": platform.AutomaticDNS(),
	})
	f := newDNSAppFixture(t, dns, "auto", "198.18.0.2")
	f.prefs.DNS.Manage = false
	if err := state.SaveDNS(f.paths.StateDir, state.DNSRecord{
		Version:  state.Version,
		Service:  "Wi-Fi",
		Original: state.DNSValue{Mode: string(platform.DNSModeAutomatic)},
		Applied:  state.DNSValue{Mode: string(platform.DNSModeExplicit), Servers: []string{"198.18.0.2"}},
	}); err != nil {
		t.Fatal(err)
	}
	a := f.app()
	if _, err := a.StartDetailed(context.Background(), StartOptions{}); err != nil {
		t.Fatalf("StartDetailed() error = %v", err)
	}
	if len(dns.writes) != 0 {
		t.Errorf("disabled DNS management wrote to system: %#v", dns.writes)
	}
	status, err := a.Status(context.Background())
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}
	foundWarning := false
	for _, check := range status.Checks {
		if check.Name == "dns" && check.Status == health.StatusWarning && strings.Contains(check.Detail, "mio stop") {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Errorf("status checks = %#v, want leftover ownership warning", status.Checks)
	}
}
