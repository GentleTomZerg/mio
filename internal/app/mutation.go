package app

import (
	"errors"
	"fmt"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/state"
)

const (
	operationStart   = "start"
	operationSwitch  = "switch"
	operationRestart = "restart"
)

// mutationTarget is the resolved provider and previous live deployment shared
// by replacement operations such as switch and restart.
type mutationTarget struct {
	record     state.Record
	resolution config.Resolution
	provider   config.Provider
	previous   activationPrevious
}

func (a *App) prepareMutationTarget(explicit string) (mutationTarget, error) {
	record, err := state.Load(a.Paths.StateDir)
	if err != nil {
		return mutationTarget{}, err
	}
	pending, pendingExists, err := state.LoadPending(a.Paths.StateDir)
	if err != nil {
		return mutationTarget{}, err
	}
	if pendingExists {
		return mutationTarget{}, fmt.Errorf("unresolved pending operation %q requires recovery", pending.Operation)
	}

	resolution, err := config.ResolveProvider(config.ResolveInput{
		Catalog:     a.Catalog,
		Preferences: a.Preferences,
		Persisted:   record.SelectedProvider,
		Explicit:    explicit,
	})
	if err != nil {
		return mutationTarget{}, err
	}
	provider, ok := a.Catalog.Find(resolution.Name)
	if !ok {
		return mutationTarget{}, fmt.Errorf("%w: provider %q does not exist", config.ErrProviderNotFound, resolution.Name)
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
				return mutationTarget{}, fmt.Errorf("process conflict: recorded pid %d is alive but has no committed deployment; refusing to replace", inst.PID)
			}
			previous.Running = true
			previous.Instance = inst
			previous.HasInstance = true
		case errors.Is(checkErr, mihomo.ErrProcessExited):
			record.Instance = nil
			if err := a.saveState(record); err != nil {
				return mutationTarget{}, fmt.Errorf("reconcile exited instance: %w", err)
			}
			previous.Record = record
		case errors.Is(checkErr, mihomo.ErrIdentityMismatch):
			return mutationTarget{}, fmt.Errorf("process conflict: recorded pid %d does not match owned instance identity; refusing to adopt or signal it", inst.PID)
		default:
			return mutationTarget{}, fmt.Errorf("inspect recorded instance: %w", checkErr)
		}
	}
	return mutationTarget{
		record:     record,
		resolution: resolution,
		provider:   provider,
		previous:   previous,
	}, nil
}
