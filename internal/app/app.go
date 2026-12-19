// Package app orchestrates mio runtime workflows over adapters and state.
package app

import (
	"context"
	"path/filepath"
	"time"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
	"github.com/GentleTomZerg/mio/internal/subscription"
)

// Process is the owned-process adapter used by app workflows.
type Process interface {
	Validate(ctx context.Context, runtimePath string) error
	Authenticate(ctx context.Context) error
	Launch(ctx context.Context, runtimePath string, opts mihomo.LaunchOptions) (mihomo.Instance, error)
	Check(inst mihomo.Instance) (platform.ProcessIdentity, error)
	Stop(ctx context.Context, inst mihomo.Instance) error
}

// SubscriptionManager supplies usable provider cache data for activation.
type SubscriptionManager interface {
	Ensure(context.Context, config.Provider) (subscription.Snapshot, error)
}

// DNSManager owns system resolver settings for the runtime lifecycle.
type DNSManager interface {
	Supported() bool
	ResolveService(ctx context.Context, selection string) (string, error)
	Read(ctx context.Context, service string) (platform.DNSConfig, error)
	Write(ctx context.Context, service string, config platform.DNSConfig) error
}

// StartOptions controls one start operation.
type StartOptions struct {
	Provider string
}

// App holds resolved configuration and adapters for one invocation.
type App struct {
	Paths         config.Paths
	Catalog       config.Catalog
	Preferences   config.Preferences
	Process       Process
	Subscriptions SubscriptionManager
	DNS           DNSManager
	Now           func() time.Time
	HealthCheck   func(context.Context, health.Target) health.Result
	TUNCheck      TUNCheckFunc

	// persistState, persistPending, discardPending, persistDNS and discardDNS
	// are optional seams used by tests to fail or crash around durable writes.
	persistState   func(stateDir string, record state.Record) error
	persistPending func(stateDir string, pending state.Pending) error
	discardPending func(stateDir string) error
	persistDNS     func(stateDir string, record state.DNSRecord) error
	discardDNS     func(stateDir string) error
}

// New constructs an App with concrete adapters.
func New(paths config.Paths, catalog config.Catalog, prefs config.Preferences) *App {
	process := mihomo.NewProcess(prefs.Mihomo.Binary, prefs.Mihomo.Home, filepath.Join(paths.StateDir, "logs"))
	return NewWithProcess(paths, catalog, prefs, process)
}

// NewWithProcess constructs an App with an injected process adapter.
func NewWithProcess(paths config.Paths, catalog config.Catalog, prefs config.Preferences, process Process) *App {
	subscriptions := subscription.NewManager(prefs.Mihomo.Binary, prefs.Mihomo.Home, prefs.Health.StartupTimeout)
	return NewWithAdapters(paths, catalog, prefs, process, subscriptions)
}

// NewWithAdapters constructs an App with injected process and subscription adapters.
func NewWithAdapters(paths config.Paths, catalog config.Catalog, prefs config.Preferences, process Process, subscriptions SubscriptionManager) *App {
	return &App{
		Paths:         paths,
		Catalog:       catalog,
		Preferences:   prefs,
		Process:       process,
		Subscriptions: subscriptions,
		DNS:           platform.NewDNS(),
		Now:           time.Now,
	}
}

func (a *App) saveState(record state.Record) error {
	if a.persistState != nil {
		return a.persistState(a.Paths.StateDir, record)
	}
	return state.Save(a.Paths.StateDir, record)
}

func (a *App) savePending(pending state.Pending) error {
	if a.persistPending != nil {
		return a.persistPending(a.Paths.StateDir, pending)
	}
	return state.SavePending(a.Paths.StateDir, pending)
}

func (a *App) clearPendingState() error {
	if a.discardPending != nil {
		return a.discardPending(a.Paths.StateDir)
	}
	return state.ClearPending(a.Paths.StateDir)
}

func (a *App) saveDNS(record state.DNSRecord) error {
	if a.persistDNS != nil {
		return a.persistDNS(a.Paths.StateDir, record)
	}
	return state.SaveDNS(a.Paths.StateDir, record)
}

func (a *App) clearDNS() error {
	if a.discardDNS != nil {
		return a.discardDNS(a.Paths.StateDir)
	}
	return state.ClearDNS(a.Paths.StateDir)
}

func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *App) runHealth(ctx context.Context, target health.Target) health.Result {
	if a.HealthCheck != nil {
		return a.HealthCheck(ctx, target)
	}
	return health.Check(ctx, target)
}

func instanceFromState(saved *state.Instance) mihomo.Instance {
	if saved == nil {
		return mihomo.Instance{}
	}
	return mihomo.Instance{
		PID:        saved.PID,
		StartedAt:  saved.StartedAt,
		StartToken: saved.StartToken,
		Executable: saved.Executable,
		Arguments:  append([]string(nil), saved.Arguments...),
		UID:        saved.UID,
	}
}

func instanceToState(inst mihomo.Instance) *state.Instance {
	return &state.Instance{
		PID:        inst.PID,
		StartedAt:  inst.StartedAt,
		StartToken: inst.StartToken,
		Executable: inst.Executable,
		Arguments:  append([]string(nil), inst.Arguments...),
		UID:        inst.UID,
	}
}
