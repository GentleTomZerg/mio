package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
	"github.com/GentleTomZerg/mio/internal/subscription"
)

const (
	DoctorBinary      = "binary"
	DoctorPaths       = "paths"
	DoctorPermissions = "permissions"
	DoctorPolicy      = "policy"
	DoctorCache       = "cache"
	DoctorConflicts   = "conflicts"
	DoctorInterrupted = "interrupted"
	DoctorDNS         = "dns"
	DoctorTUN         = "tun"
)

// DoctorCheck is one read-only diagnostic with a stable identifier.
type DoctorCheck struct {
	Name     string `json:"name"`
	Status   string `json:"status"`
	Detail   string `json:"detail,omitempty"`
	Guidance string `json:"guidance,omitempty"`
}

// DoctorReport is the complete read-only diagnostic report.
type DoctorReport struct {
	Checks   []DoctorCheck `json:"checks"`
	Warnings []string      `json:"warnings"`
}

// DoctorOptions carries tolerant configuration-loading outcomes from the CLI.
type DoctorOptions struct {
	PreferencesError error
	ProvidersError   error
}

type binaryResolver interface {
	ResolveBinary() (string, error)
}

// Doctor inspects the installation without fetching, elevating, repairing,
// writing files, changing DNS or signaling processes.
func (a *App) Doctor(ctx context.Context, options ...DoctorOptions) DoctorReport {
	if ctx == nil {
		ctx = context.Background()
	}
	var opts DoctorOptions
	if len(options) > 0 {
		opts = options[0]
	}
	fallback := opts.PreferencesError != nil
	checks := []DoctorCheck{
		a.doctorBinary(fallback),
		a.doctorPaths(fallback),
		a.doctorPermissions(),
	}
	checks = append(checks,
		a.doctorPolicy(opts),
		a.doctorCache(fallback),
		a.doctorConflicts(),
		a.doctorInterrupted(ctx),
		a.doctorDNS(ctx, fallback),
		a.doctorTUN(ctx, fallback),
	)
	report := DoctorReport{
		Checks:   checks,
		Warnings: make([]string, 0),
	}
	for _, check := range checks {
		if check.Status == health.StatusWarning {
			msg := check.Name
			if check.Detail != "" {
				msg += ": " + check.Detail
			}
			report.Warnings = append(report.Warnings, msg)
		}
	}
	return report
}

// HasFailure reports whether an operational check failed.
func (r DoctorReport) HasFailure() bool {
	for _, check := range r.Checks {
		if check.Status == health.StatusFail {
			return true
		}
	}
	return false
}

func (a *App) doctorBinary(prefsFallback bool) DoctorCheck {
	binary := strings.TrimSpace(a.Preferences.Mihomo.Binary)
	if binary == "" {
		return DoctorCheck{
			Name:     DoctorBinary,
			Status:   health.StatusFail,
			Detail:   "mihomo binary is not configured",
			Guidance: "Set mihomo.binary in mio.yaml or install mihomo on PATH.",
		}
	}
	var path string
	var err error
	if resolver, ok := a.Process.(binaryResolver); ok {
		path, err = resolver.ResolveBinary()
	} else {
		path, err = mihomo.ResolveBinaryPath(binary)
	}
	if err != nil {
		detail := "mihomo binary is unavailable: " + sanitizeDoctorError(err)
		if prefsFallback {
			detail += " (using default preferences)"
		}
		return DoctorCheck{
			Name:     DoctorBinary,
			Status:   health.StatusFail,
			Detail:   detail,
			Guidance: "Install mihomo or correct mihomo.binary in mio.yaml, then run 'mio doctor' again.",
		}
	}
	detail := path
	if prefsFallback {
		detail += " (using default preferences)"
	}
	return DoctorCheck{Name: DoctorBinary, Status: health.StatusPass, Detail: detail}
}

func (a *App) doctorPaths(prefsFallback bool) DoctorCheck {
	type target struct {
		label string
		path  string
	}
	targets := []target{
		{"config directory", a.Paths.ConfigDir},
		{"state directory", a.Paths.StateDir},
		{"upstream home", a.Preferences.Mihomo.Home},
	}
	var missing []string
	var problems []string
	parts := make([]string, 0, len(targets))
	for _, item := range targets {
		info, err := os.Stat(item.path)
		switch {
		case err == nil && !info.IsDir():
			problems = append(problems, fmt.Sprintf("%s %s is not a directory", item.label, item.path))
		case err == nil:
			parts = append(parts, fmt.Sprintf("%s %s", item.label, item.path))
		case os.IsNotExist(err):
			missing = append(missing, fmt.Sprintf("%s %s", item.label, item.path))
		default:
			problems = append(problems, fmt.Sprintf("cannot inspect %s %s", item.label, item.path))
		}
	}
	if len(problems) > 0 {
		return DoctorCheck{
			Name:     DoctorPaths,
			Status:   health.StatusFail,
			Detail:   strings.Join(problems, "; "),
			Guidance: "Correct the resolved configuration, state, and upstream paths before running mio.",
		}
	}
	configPresent := dirExists(a.Paths.ConfigDir)
	if !configPresent {
		return DoctorCheck{
			Name:     DoctorPaths,
			Status:   health.StatusWarning,
			Detail:   "configuration directory is not initialized: " + a.Paths.ConfigDir,
			Guidance: "Run 'mio init' and add provider definitions to providers.yaml.",
		}
	}
	detail := strings.Join(parts, "; ")
	if prefsFallback {
		detail += " (using default preferences)"
	}
	if len(missing) > 0 {
		detail += "; not created yet: " + strings.Join(missing, ", ")
		return DoctorCheck{Name: DoctorPaths, Status: health.StatusInfo, Detail: detail}
	}
	return DoctorCheck{Name: DoctorPaths, Status: health.StatusPass, Detail: detail}
}

func (a *App) doctorPermissions() DoctorCheck {
	failures := make([]string, 0)
	present := 0
	inspect := func(label, path string, wantDir bool, wantMode os.FileMode) {
		info, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				return
			}
			failures = append(failures, fmt.Sprintf("cannot inspect %s %s", label, path))
			return
		}
		present++
		if wantDir && !info.IsDir() {
			failures = append(failures, fmt.Sprintf("%s %s is not a directory", label, path))
			return
		}
		if !wantDir && info.IsDir() {
			failures = append(failures, fmt.Sprintf("%s %s is a directory", label, path))
			return
		}
		if got := info.Mode().Perm(); got != wantMode {
			failures = append(failures, fmt.Sprintf("%s %s permissions %04o, want %04o", label, path, got, wantMode))
		}
	}

	inspect("config directory", a.Paths.ConfigDir, true, 0o700)
	for _, name := range []string{"base.yaml", "providers.yaml", "mio.yaml"} {
		inspect(name, filepath.Join(a.Paths.ConfigDir, name), false, 0o600)
	}
	for _, path := range state.ProtectedPaths(a.Paths.StateDir) {
		if path.Dir {
			inspect(path.Label, path.Path, true, 0o700)
		} else {
			inspect(path.Label, path.Path, false, 0o600)
		}
	}
	for _, target := range []struct {
		label string
		path  string
	}{
		{"upstream home", a.Preferences.Mihomo.Home},
		{"provider cache directory", filepath.Join(a.Preferences.Mihomo.Home, "proxy_providers")},
	} {
		if target.path == "" || target.path == "proxy_providers" {
			continue
		}
		info, err := os.Stat(target.path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			failures = append(failures, fmt.Sprintf("cannot inspect %s %s", target.label, target.path))
			continue
		}
		present++
		if !info.IsDir() {
			failures = append(failures, fmt.Sprintf("%s %s is not a directory", target.label, target.path))
			continue
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && !platform.RunningAsRoot() && int(stat.Uid) != os.Getuid() {
			failures = append(failures, fmt.Sprintf("%s %s is owned by uid %d, not the invoking user %d", target.label, target.path, stat.Uid, os.Getuid()))
		}
	}
	if len(failures) > 0 {
		return DoctorCheck{
			Name:     DoctorPermissions,
			Status:   health.StatusFail,
			Detail:   strings.Join(failures, "; "),
			Guidance: "Restore private permissions (0700 directories, 0600 files) with chmod and repair root-owned upstream files once with 'sudo chown -R <user>:<group> <path>', then run 'mio doctor' again.",
		}
	}
	if present == 0 {
		return DoctorCheck{Name: DoctorPermissions, Status: health.StatusInfo, Detail: "no mio-owned paths exist yet"}
	}
	return DoctorCheck{Name: DoctorPermissions, Status: health.StatusPass, Detail: "mio-owned directories and files use private permissions"}
}

func (a *App) doctorPolicy(opts DoctorOptions) DoctorCheck {
	basePath := filepath.Join(a.Paths.ConfigDir, "base.yaml")
	providersPath := filepath.Join(a.Paths.ConfigDir, "providers.yaml")
	prefsPath := filepath.Join(a.Paths.ConfigDir, "mio.yaml")
	baseExists := fileExists(basePath)
	providersExists := fileExists(providersPath)
	prefsExists := fileExists(prefsPath)

	if !baseExists && !providersExists && !prefsExists {
		return DoctorCheck{
			Name:     DoctorPolicy,
			Status:   health.StatusWarning,
			Detail:   "configuration is not initialized in " + a.Paths.ConfigDir,
			Guidance: "Run 'mio init', edit providers.yaml, then run 'mio config validate'.",
		}
	}

	failures := make([]string, 0)
	if !baseExists {
		failures = append(failures, "base.yaml is missing")
	}
	if !providersExists {
		failures = append(failures, "providers.yaml is missing")
	}
	if baseExists {
		if _, err := config.LoadBase(basePath); err != nil {
			failures = append(failures, "base.yaml is invalid: "+sanitizeDoctorError(err))
		}
	}
	if providersExists && opts.ProvidersError != nil {
		failures = append(failures, "providers.yaml is invalid: "+sanitizeDoctorError(opts.ProvidersError))
	}
	if prefsExists && opts.PreferencesError != nil {
		failures = append(failures, "mio.yaml is invalid: "+sanitizeDoctorError(opts.PreferencesError))
	}
	if len(failures) > 0 {
		return DoctorCheck{
			Name:     DoctorPolicy,
			Status:   health.StatusFail,
			Detail:   strings.Join(failures, "; "),
			Guidance: "Correct the reported configuration fields in the config directory, then run 'mio config validate'.",
		}
	}

	if a.Catalog.Len() == 0 {
		return DoctorCheck{
			Name:     DoctorPolicy,
			Status:   health.StatusWarning,
			Detail:   "no providers are defined in providers.yaml",
			Guidance: "Add one provider definition to providers.yaml, then run 'mio config validate'.",
		}
	}

	var selected string
	var selectionErr error
	record, recordErr := state.Load(a.Paths.StateDir)
	persisted := ""
	if recordErr == nil {
		persisted = record.SelectedProvider
	}
	resolution, err := config.ResolveProvider(config.ResolveInput{
		Catalog:     a.Catalog,
		Preferences: a.Preferences,
		Persisted:   persisted,
	})
	if err != nil {
		selectionErr = err
	} else {
		selected = resolution.Name
		provider, ok := a.Catalog.Find(selected)
		if !ok {
			selectionErr = fmt.Errorf("%w: provider %q does not exist", config.ErrProviderNotFound, selected)
		} else {
			base, baseErr := config.LoadBase(basePath)
			if baseErr != nil {
				selectionErr = baseErr
			} else {
				snapshot, snapshotErr := subscription.LoadSnapshot(provider, a.Preferences.Mihomo.Home)
				node := snapshot.Node
				if snapshotErr != nil {
					node = nil
				}
				built, buildErr := config.Build(config.BuildInput{
					Base:         base,
					Subscription: node,
					Provider:     provider,
				})
				if buildErr != nil {
					selectionErr = buildErr
				} else if validateErr := config.ValidateRuntime(built.Runtime, provider.Name); validateErr != nil {
					selectionErr = validateErr
				}
			}
		}
	}

	if selectionErr != nil {
		if errors.Is(selectionErr, config.ErrAmbiguousProvider) {
			return DoctorCheck{
				Name:     DoctorPolicy,
				Status:   health.StatusWarning,
				Detail:   "provider selection is unresolved: " + sanitizeDoctorError(selectionErr),
				Guidance: "Run 'mio provider switch NAME' or set default-provider in mio.yaml, then run 'mio doctor' again.",
			}
		}
		return DoctorCheck{
			Name:     DoctorPolicy,
			Status:   health.StatusFail,
			Detail:   "policy validation failed: " + sanitizeDoctorError(selectionErr),
			Guidance: "Correct the reported configuration or prepare the imported cache with 'mio provider switch NAME', then run 'mio doctor' again.",
		}
	}
	return DoctorCheck{
		Name:   DoctorPolicy,
		Status: health.StatusPass,
		Detail: fmt.Sprintf("configuration and import policy are valid for provider %s", selected),
	}
}

func (a *App) doctorCache(prefsFallback bool) DoctorCheck {
	if a.Catalog.Len() == 0 {
		return DoctorCheck{Name: DoctorCache, Status: health.StatusInfo, Detail: "no cache paths to inspect"}
	}
	now := a.now()
	names := a.Catalog.Names()
	parts := make([]string, 0, len(names))
	var failures []string
	var warnings []string
	inspected := 0
	for _, name := range names {
		provider, ok := a.Catalog.Find(name)
		if !ok {
			continue
		}
		if _, ok := provider.CachePath(); !ok {
			parts = append(parts, name+": no cache path configured")
			continue
		}
		inspected++
		snapshot, err := subscription.LoadSnapshot(provider, a.Preferences.Mihomo.Home)
		if err != nil {
			if errors.Is(err, subscription.ErrCacheMalformed) {
				failures = append(failures, name+": cache document is malformed")
			} else {
				failures = append(failures, name+": cache is unreadable")
			}
			continue
		}
		if !snapshot.Exists {
			parts = append(parts, name+": cache missing")
			warnings = append(warnings, name)
			continue
		}
		age := now.Sub(snapshot.ModTime)
		if age < 0 {
			age = 0
		}
		if interval, ok := provider.Interval(); ok && age > interval {
			parts = append(parts, name+": cache stale")
			warnings = append(warnings, name)
		} else {
			parts = append(parts, name+": cache fresh")
		}
	}
	suffix := ""
	if prefsFallback {
		suffix = " (using default preferences)"
	}
	if len(failures) > 0 {
		return DoctorCheck{
			Name:     DoctorCache,
			Status:   health.StatusFail,
			Detail:   strings.Join(failures, "; ") + suffix,
			Guidance: "Inspect or remove invalid cache files, then run 'mio provider switch NAME' to prepare a valid cache.",
		}
	}
	if inspected == 0 {
		return DoctorCheck{Name: DoctorCache, Status: health.StatusInfo, Detail: "providers do not configure cache paths"}
	}
	if len(warnings) > 0 {
		return DoctorCheck{
			Name:     DoctorCache,
			Status:   health.StatusWarning,
			Detail:   strings.Join(parts, "; ") + suffix,
			Guidance: "Run 'mio provider switch NAME' or 'mio start' when ready to prepare missing or stale caches.",
		}
	}
	return DoctorCheck{Name: DoctorCache, Status: health.StatusPass, Detail: strings.Join(parts, "; ") + suffix}
}

func (a *App) doctorConflicts() DoctorCheck {
	record, err := state.Load(a.Paths.StateDir)
	if err != nil {
		return DoctorCheck{
			Name:     DoctorConflicts,
			Status:   health.StatusFail,
			Detail:   "committed state is unreadable: " + sanitizeDoctorError(err),
			Guidance: "Restore private state permissions or repair the state directory, then run 'mio doctor' again.",
		}
	}
	var failures []string
	var warnings []string
	var notes []string

	if record.SelectedProvider != "" {
		if _, ok := a.Catalog.Find(record.SelectedProvider); !ok && a.Catalog.Len() > 0 {
			warnings = append(warnings, fmt.Sprintf("persisted selection provider %q is not defined in providers.yaml", record.SelectedProvider))
		}
	}
	if record.Instance != nil {
		if record.Deployment == nil || record.Deployment.Generation == "" || record.Deployment.Provider == "" {
			failures = append(failures, "recorded process has no committed deployment")
		} else {
			_, checkErr := a.Process.Check(instanceFromState(record.Instance))
			switch {
			case checkErr == nil:
				notes = append(notes, fmt.Sprintf("owned process pid %d is alive for provider %s (generation %s)", record.Instance.PID, record.Deployment.Provider, record.Deployment.Generation))
			case errors.Is(checkErr, mihomo.ErrProcessExited):
				warnings = append(warnings, fmt.Sprintf("recorded pid %d is not running; stale instance evidence remains", record.Instance.PID))
			case errors.Is(checkErr, mihomo.ErrIdentityMismatch):
				failures = append(failures, fmt.Sprintf("recorded pid %d does not match owned identity; foreign process left untouched", record.Instance.PID))
			default:
				failures = append(failures, fmt.Sprintf("cannot inspect recorded pid %d", record.Instance.PID))
			}
		}
	}
	if record.Deployment != nil {
		deployment := record.Deployment
		if deployment.Provider == "" || deployment.Generation == "" {
			failures = append(failures, "committed deployment is incomplete")
		} else {
			if _, ok := a.Catalog.Find(deployment.Provider); !ok && a.Catalog.Len() > 0 {
				failures = append(failures, fmt.Sprintf("deployed provider %q is not defined in providers.yaml", deployment.Provider))
			}
			runtimeData, readErr := state.ReadRuntime(a.Paths.StateDir, deployment.Generation)
			if readErr != nil {
				failures = append(failures, fmt.Sprintf("deployment generation %s runtime is unavailable", deployment.Generation))
			} else if validateErr := config.ValidateRuntime(runtimeData, deployment.Provider); validateErr != nil {
				failures = append(failures, fmt.Sprintf("deployment generation %s runtime conflicts with provider %s", deployment.Generation, deployment.Provider))
			} else {
				notes = append(notes, fmt.Sprintf("deployment generation %s is valid for provider %s", deployment.Generation, deployment.Provider))
			}
		}
		if a.Catalog.Len() > 0 && record.SelectedProvider != "" && deployment.Provider != record.SelectedProvider {
			notes = append(notes, fmt.Sprintf("provider %s is running temporarily while %s remains selected", deployment.Provider, record.SelectedProvider))
		}
	}
	if record.Deployment == nil && record.Instance == nil {
		notes = append(notes, "no committed deployment exists yet")
	}
	if len(failures) > 0 {
		return DoctorCheck{
			Name:     DoctorConflicts,
			Status:   health.StatusFail,
			Detail:   strings.Join(append(failures, warnings...), "; "),
			Guidance: "Resolve provider, runtime, or ownership conflicts without signaling foreign processes, then run 'mio stop' to clear stale evidence.",
		}
	}
	if len(warnings) > 0 {
		return DoctorCheck{
			Name:     DoctorConflicts,
			Status:   health.StatusWarning,
			Detail:   strings.Join(append(warnings, notes...), "; "),
			Guidance: "Review stale provider/runtime evidence and run 'mio stop' to clean it up.",
		}
	}
	return DoctorCheck{Name: DoctorConflicts, Status: health.StatusPass, Detail: strings.Join(notes, "; ")}
}

func (a *App) doctorInterrupted(ctx context.Context) DoctorCheck {
	pending, pendingExists, pendingErr := state.LoadPending(a.Paths.StateDir)
	record, recordErr := state.Load(a.Paths.StateDir)

	var failures []string
	var warnings []string
	if pendingErr != nil {
		failures = append(failures, "interrupted evidence is unreadable: "+sanitizeDoctorError(pendingErr))
	}
	if recordErr != nil {
		failures = append(failures, "committed state is unreadable: "+sanitizeDoctorError(recordErr))
	}
	if pendingErr == nil && pendingExists {
		if strings.TrimSpace(pending.Operation) == "" {
			failures = append(failures, "interrupted evidence has no operation")
		} else {
			detail := fmt.Sprintf("interrupted %s operation in phase %s", pending.Operation, pending.Phase)
			if pending.Candidate != "" {
				detail += fmt.Sprintf(" (candidate generation %s)", pending.Candidate)
			}
			warnings = append(warnings, detail)
		}
	}

	if recordErr == nil {
		var pendingForInspect *state.Pending
		if pendingErr == nil && pendingExists {
			pendingForInspect = &pending
		}
		report, inspectErr := a.inspectOwnedProcesses(ctx, record, pendingForInspect)
		if inspectErr != nil {
			failures = append(failures, "cannot inspect owned processes: "+sanitizeDoctorError(inspectErr))
		} else {
			for _, process := range report.withStatus(processAmbiguous) {
				failures = append(failures, fmt.Sprintf("%s pid %d ownership is ambiguous: %s; foreign process left untouched", describeProcessSource(process), process.Instance.PID, sanitizeDoctorError(process.Err)))
			}
			for _, process := range report.unaccountedVerified(record) {
				detail := fmt.Sprintf("live owned process pid %d discovered by runtime path scan", process.Instance.PID)
				if process.Generation != "" {
					detail += fmt.Sprintf(" (generation %s)", process.Generation)
				}
				warnings = append(warnings, detail)
			}
		}
	}

	if len(failures) > 0 {
		return DoctorCheck{
			Name:     DoctorInterrupted,
			Status:   health.StatusFail,
			Detail:   strings.Join(append(failures, warnings...), "; "),
			Guidance: "Resolve the reported ownership or evidence problem without signaling foreign processes, then run 'mio stop' to clean verified artifacts and run 'mio doctor' again.",
		}
	}
	if len(warnings) > 0 {
		guidance := "Run 'mio stop' to clean up the unrecorded live owned process, then retry your intended command; run 'mio doctor' again afterward."
		if pendingErr == nil && pendingExists {
			if next := nextCommandAfterStop(pending); next != "" {
				guidance = fmt.Sprintf("Run 'mio stop' to clean up the interrupted state, then run '%s' as intended; run 'mio doctor' again afterward.", next)
			} else {
				guidance = "Run 'mio stop' to clean up the interrupted state, then retry your intended command; run 'mio doctor' again afterward."
			}
		}
		return DoctorCheck{
			Name:     DoctorInterrupted,
			Status:   health.StatusWarning,
			Detail:   strings.Join(warnings, "; "),
			Guidance: guidance,
		}
	}
	return DoctorCheck{Name: DoctorInterrupted, Status: health.StatusPass, Detail: "no interrupted operation"}
}

func nextCommandAfterStop(pending state.Pending) string {
	switch pending.Operation {
	case "stop":
		return "mio stop"
	case "switch":
		if pending.IntendedSelection != "" {
			return "mio provider switch " + pending.IntendedSelection
		}
		return "mio provider switch NAME"
	case "start":
		if pending.CandidateProvider != "" && pending.CandidateProvider != pending.PreviousSelection {
			return "mio start --provider " + pending.CandidateProvider
		}
		return "mio start"
	case "restart":
		if pending.CandidateProvider != "" && pending.CandidateProvider != pending.PreviousProvider {
			return "mio restart --provider " + pending.CandidateProvider
		}
		return "mio restart"
	default:
		return ""
	}
}

func (a *App) doctorDNSUnreadable(err error) DoctorCheck {
	return DoctorCheck{
		Name:     DoctorDNS,
		Status:   health.StatusFail,
		Detail:   "DNS ownership evidence is unreadable: " + sanitizeDoctorError(err),
		Guidance: "Restore state permissions or preserve DNS evidence, then run 'mio stop' to clean it up.",
	}
}

func (a *App) doctorDNS(ctx context.Context, prefsFallback bool) DoctorCheck {
	manager := a.dnsManager()
	suffix := ""
	if prefsFallback {
		suffix = " (using default preferences)"
	}
	if !a.Preferences.DNS.Manage {
		record, exists, err := state.LoadDNS(a.Paths.StateDir)
		if err != nil {
			return a.doctorDNSUnreadable(err)
		}
		if exists {
			return DoctorCheck{
				Name:     DoctorDNS,
				Status:   health.StatusWarning,
				Detail:   fmt.Sprintf("managed DNS is disabled but ownership evidence for service %q remains", record.Service) + suffix,
				Guidance: "Run 'mio stop' to restore and clear owned DNS evidence.",
			}
		}
		return DoctorCheck{Name: DoctorDNS, Status: health.StatusInfo, Detail: "managed system DNS is disabled" + suffix}
	}
	if !manager.Supported() {
		return DoctorCheck{Name: DoctorDNS, Status: health.StatusInfo, Detail: "managed system DNS is not supported on this platform"}
	}
	record, exists, err := state.LoadDNS(a.Paths.StateDir)
	if err != nil {
		return a.doctorDNSUnreadable(err)
	}
	if !exists {
		if record, loadErr := state.Load(a.Paths.StateDir); loadErr == nil && record.Instance != nil {
			if _, checkErr := a.Process.Check(instanceFromState(record.Instance)); checkErr == nil {
				return DoctorCheck{
					Name:     DoctorDNS,
					Status:   health.StatusFail,
					Detail:   "running deployment has no managed DNS ownership record" + suffix,
					Guidance: "Correct the cause, then run 'mio restart' to restore DNS ownership.",
				}
			}
		}
		return DoctorCheck{
			Name:     DoctorDNS,
			Status:   health.StatusInfo,
			Detail:   "no managed DNS ownership record" + suffix,
			Guidance: "Managed DNS ownership is recorded when a deployment with DNS management is activated.",
		}
	}
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	target, err := manager.ResolveService(checkCtx, a.Preferences.DNS.NetworkService)
	if err != nil {
		return DoctorCheck{
			Name:     DoctorDNS,
			Status:   health.StatusFail,
			Detail:   fmt.Sprintf("cannot resolve configured DNS service; ownership evidence for %q retained", record.Service) + suffix,
			Guidance: "Correct the network service configuration or system state, then run 'mio stop' to restore DNS.",
		}
	}
	if target != record.Service {
		return DoctorCheck{
			Name:     DoctorDNS,
			Status:   health.StatusFail,
			Detail:   fmt.Sprintf("configured DNS service %q does not match recorded service %q", target, record.Service) + suffix,
			Guidance: "Restore the configured network service, then run 'mio stop' to restore DNS.",
		}
	}
	current, err := manager.Read(checkCtx, record.Service)
	if err != nil {
		return DoctorCheck{
			Name:     DoctorDNS,
			Status:   health.StatusFail,
			Detail:   fmt.Sprintf("cannot inspect DNS for service %q; ownership evidence retained", record.Service) + suffix,
			Guidance: "Correct system DNS readability, then run 'mio stop' to restore DNS.",
		}
	}
	original := platformDNSConfig(record.Original)
	applied := platformDNSConfig(record.Applied)
	desired := desiredDNSConfig(a.Preferences)
	switch {
	case current.Equal(applied) && applied.Equal(desired):
		return DoctorCheck{
			Name:   DoctorDNS,
			Status: health.StatusPass,
			Detail: fmt.Sprintf("service %q uses managed DNS %s", record.Service, strings.Join(applied.Servers, ", ")) + suffix,
		}
	case current.Equal(applied):
		return DoctorCheck{
			Name:     DoctorDNS,
			Status:   health.StatusFail,
			Detail:   fmt.Sprintf("recorded applied DNS %s does not match configured server %s", applied, desired) + suffix,
			Guidance: "Align dns.server with the recorded ownership or run 'mio stop' to restore original DNS.",
		}
	case current.Equal(original):
		return DoctorCheck{
			Name:     DoctorDNS,
			Status:   health.StatusWarning,
			Detail:   fmt.Sprintf("service %q is already restored but ownership evidence remains", record.Service) + suffix,
			Guidance: "Run 'mio stop' to finish DNS cleanup after correcting any other checks.",
		}
	default:
		return DoctorCheck{
			Name:     DoctorDNS,
			Status:   health.StatusWarning,
			Detail:   fmt.Sprintf("DNS for service %q was changed externally; current value preserved", record.Service) + suffix,
			Guidance: "Review the external change, then run 'mio stop' to clean up retained DNS evidence.",
		}
	}
}

func (a *App) doctorTUN(ctx context.Context, prefsFallback bool) DoctorCheck {
	suffix := ""
	if prefsFallback {
		suffix = " (using default preferences)"
	}
	record, err := state.Load(a.Paths.StateDir)
	if err != nil {
		return DoctorCheck{
			Name:     DoctorTUN,
			Status:   health.StatusFail,
			Detail:   "committed state is unreadable: " + sanitizeDoctorError(err) + suffix,
			Guidance: "Repair state permissions before checking TUN status.",
		}
	}
	var requirements config.RuntimeRequirements
	source := ""
	haveRequirements := false
	if record.Deployment != nil && record.Deployment.Generation != "" {
		if data, readErr := state.ReadRuntime(a.Paths.StateDir, record.Deployment.Generation); readErr == nil {
			if derived, deriveErr := config.DeriveRequirements(data); deriveErr == nil {
				requirements = derived
				source = "deployed runtime"
				haveRequirements = true
			}
		}
	}
	if !haveRequirements {
		basePath := filepath.Join(a.Paths.ConfigDir, "base.yaml")
		if derived, loadErr := config.LoadRequirements(basePath); loadErr == nil {
			requirements = derived
			source = "base.yaml"
			haveRequirements = true
		}
	}
	if !haveRequirements {
		return DoctorCheck{Name: DoctorTUN, Status: health.StatusInfo, Detail: "TUN requirements are not available yet" + suffix}
	}
	if !requirements.TUN {
		return DoctorCheck{Name: DoctorTUN, Status: health.StatusInfo, Detail: "TUN is not enabled" + suffix}
	}
	if record.Instance != nil {
		inst := instanceFromState(record.Instance)
		if _, checkErr := a.Process.Check(inst); checkErr == nil {
			if err := a.checkTUN(ctx, requirements); err != nil {
				return DoctorCheck{
					Name:     DoctorTUN,
					Status:   health.StatusFail,
					Detail:   "TUN is enabled but not active: " + sanitizeDoctorError(err) + suffix,
					Guidance: "Inspect the runtime log and TUN privilege setup, then run 'mio restart' to restore TUN.",
				}
			}
			return DoctorCheck{Name: DoctorTUN, Status: health.StatusPass, Detail: "TUN interface is active for deployed provider" + suffix}
		}
	}
	return DoctorCheck{
		Name:   DoctorTUN,
		Status: health.StatusInfo,
		Detail: fmt.Sprintf("TUN is enabled in %s; starting a deployment will require sudo elevation", source) + suffix,
	}
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func sanitizeDoctorError(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	// Config and parser errors carry locations and field names, never values.
	// Strip line breaks and cap length so raw documents cannot leak through.
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 240 {
		text = text[:237] + "..."
	}
	return text
}
