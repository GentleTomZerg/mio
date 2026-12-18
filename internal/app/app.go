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
)

// Process is the owned-process adapter used by app workflows.
type Process interface {
	Validate(ctx context.Context, runtimePath string) error
	Launch(ctx context.Context, runtimePath string) (mihomo.Instance, error)
	Check(inst mihomo.Instance) (platform.ProcessIdentity, error)
	Stop(ctx context.Context, inst mihomo.Instance) error
}

// StartOptions controls one start operation.
type StartOptions struct {
	Provider string
}

// App holds resolved configuration and adapters for one invocation.
type App struct {
	Paths       config.Paths
	Catalog     config.Catalog
	Preferences config.Preferences
	Process     Process
	Now         func() time.Time
	HealthCheck func(context.Context, health.Target) health.Result
}

// New constructs an App with concrete adapters.
func New(paths config.Paths, catalog config.Catalog, prefs config.Preferences) *App {
	process := mihomo.NewProcess(prefs.Mihomo.Binary, prefs.Mihomo.Home, filepath.Join(paths.StateDir, "logs"))
	return NewWithProcess(paths, catalog, prefs, process)
}

// NewWithProcess constructs an App with an injected process adapter.
func NewWithProcess(paths config.Paths, catalog config.Catalog, prefs config.Preferences, process Process) *App {
	return &App{
		Paths:       paths,
		Catalog:     catalog,
		Preferences: prefs,
		Process:     process,
		Now:         time.Now,
	}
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
