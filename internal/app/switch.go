package app

import (
	"context"
	"fmt"
	"strings"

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
	lock, err := state.AcquireLock(a.Paths.StateDir, operationSwitch)
	if err != nil {
		return SwitchResult{}, err
	}
	defer lock.Release()

	if _, err := a.reconcilePendingLocked(ctx); err != nil {
		return SwitchResult{}, err
	}

	target, err := a.prepareMutationTarget(name)
	if err != nil {
		return SwitchResult{}, err
	}

	activated, err := a.activate(ctx, activationRequest{
		Operation:         operationSwitch,
		Provider:          target.provider,
		IntendedSelection: target.resolution.Name,
		CommitSelection:   true,
		Launch:            target.previous.Running,
		Replace:           target.previous.Running,
		Previous:          target.previous,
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
