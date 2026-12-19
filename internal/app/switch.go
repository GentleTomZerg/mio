package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/state"
)

// SwitchResult describes the outcome of one provider switch.
type SwitchResult struct {
	Provider           string
	Generation         string
	PreviousGeneration string
	Running            bool
	Instance           mihomo.Instance
	Checks             []health.CheckResult
	Warnings           []string
}

// Switch prepares and validates one provider and commits selection only after
// successful activation when running. A stopped switch validates and commits
// without launching.
func (a *App) Switch(ctx context.Context, name string) error {
	_, err := a.SwitchDetailed(ctx, name)
	return err
}

// SwitchDetailed performs Switch and returns terminal summary data.
func (a *App) SwitchDetailed(ctx context.Context, name string) (SwitchResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(name) == "" {
		return SwitchResult{}, fmt.Errorf("provider name must not be empty")
	}
	lock, err := state.AcquireLock(a.Paths.StateDir, "switch")
	if err != nil {
		return SwitchResult{}, err
	}
	defer lock.Release()

	record, err := state.Load(a.Paths.StateDir)
	if err != nil {
		return SwitchResult{}, err
	}
	pending, pendingExists, err := state.LoadPending(a.Paths.StateDir)
	if err != nil {
		return SwitchResult{}, err
	}
	if pendingExists {
		return SwitchResult{}, fmt.Errorf("unresolved pending operation %q requires recovery", pending.Operation)
	}

	resolution, err := config.ResolveProvider(config.ResolveInput{
		Catalog:     a.Catalog,
		Preferences: a.Preferences,
		Persisted:   record.SelectedProvider,
		Explicit:    name,
	})
	if err != nil {
		return SwitchResult{}, err
	}
	provider, ok := a.Catalog.Find(resolution.Name)
	if !ok {
		return SwitchResult{}, fmt.Errorf("%w: provider %q does not exist", config.ErrProviderNotFound, resolution.Name)
	}

	previous := activationPrevious{
		Record:    record,
		Selection: record.SelectedProvider,
	}
	if record.Deployment != nil {
		previous.Generation = record.Deployment.Generation
		previous.Provider = record.Deployment.Provider
	}
	if record.Instance != nil {
		inst := instanceFromState(record.Instance)
		_, checkErr := a.Process.Check(inst)
		switch {
		case checkErr == nil:
			if previous.Generation == "" || previous.Provider == "" {
				return SwitchResult{}, fmt.Errorf("process conflict: recorded pid %d is alive but has no committed deployment; refusing to replace", inst.PID)
			}
			previous.Running = true
			previous.Instance = inst
			previous.HasInstance = true
		case errors.Is(checkErr, mihomo.ErrProcessExited):
			record.Instance = nil
			if err := a.saveState(record); err != nil {
				return SwitchResult{}, fmt.Errorf("reconcile exited instance: %w", err)
			}
			previous.Record = record
		case errors.Is(checkErr, mihomo.ErrIdentityMismatch):
			return SwitchResult{}, fmt.Errorf("process conflict: recorded pid %d does not match owned instance identity; refusing to adopt or signal it", inst.PID)
		default:
			return SwitchResult{}, fmt.Errorf("inspect recorded instance: %w", checkErr)
		}
	}

	activated, err := a.activate(ctx, activationRequest{
		Operation:         "switch",
		Provider:          provider,
		IntendedSelection: resolution.Name,
		CommitSelection:   true,
		Launch:            previous.Running,
		Replace:           previous.Running,
		Previous:          previous,
	})
	if err != nil {
		return SwitchResult{}, err
	}
	return SwitchResult{
		Provider:           activated.Provider,
		Generation:         activated.Generation,
		PreviousGeneration: activated.PreviousGeneration,
		Running:            activated.Running,
		Instance:           activated.Instance,
		Checks:             activated.Checks,
		Warnings:           activated.Warnings,
	}, nil
}
