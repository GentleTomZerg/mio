package app

import (
	"context"

	"github.com/GentleTomZerg/mio/internal/health"
	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/state"
)

// RestartResult describes the outcome of one restart operation.
type RestartResult struct {
	Provider           string
	Generation         string
	PreviousGeneration string
	Instance           mihomo.Instance
	Checks             []health.CheckResult
	Warnings           []string
}

// Restart prepares a fresh generation, replaces the owned process when running,
// and starts it when stopped. Persisted selection is never changed.
func (a *App) Restart(ctx context.Context, opts StartOptions) error {
	_, err := a.RestartDetailed(ctx, opts)
	return err
}

// RestartDetailed performs Restart and returns terminal summary data.
func (a *App) RestartDetailed(ctx context.Context, opts StartOptions) (RestartResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	lock, err := state.AcquireLock(a.Paths.StateDir, operationRestart)
	if err != nil {
		return RestartResult{}, err
	}
	defer lock.Release()

	if _, err := a.reconcilePendingLocked(ctx); err != nil {
		return RestartResult{}, err
	}

	target, err := a.prepareMutationTarget(opts.Provider)
	if err != nil {
		return RestartResult{}, err
	}

	activated, err := a.activate(ctx, activationRequest{
		Operation:         operationRestart,
		Provider:          target.provider,
		IntendedSelection: target.record.SelectedProvider,
		CommitSelection:   false,
		Launch:            true,
		Replace:           target.previous.Running,
		Previous:          target.previous,
	})
	if err != nil {
		return RestartResult{}, err
	}
	return RestartResult{
		Provider:           activated.Provider,
		Generation:         activated.Generation,
		PreviousGeneration: activated.PreviousGeneration,
		Instance:           activated.Instance,
		Checks:             activated.Checks,
		Warnings:           activated.Warnings,
	}, nil
}
