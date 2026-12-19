package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
)

// StopResult describes the outcome of a stop operation.
type StopResult struct {
	AlreadyStopped bool
	Provider       string
	Generation     string
	Warnings       []string
}

// Stop signals only the verified owned instance and reconciles state.
func (a *App) Stop(ctx context.Context) error {
	_, err := a.StopDetailed(ctx)
	return err
}

// StopDetailed performs Stop and returns terminal summary data.
func (a *App) StopDetailed(ctx context.Context) (StopResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := os.Stat(a.Paths.StateDir); err != nil {
		if os.IsNotExist(err) {
			return StopResult{AlreadyStopped: true}, nil
		}
		return StopResult{}, fmt.Errorf("inspect state directory %s: %w", a.Paths.StateDir, err)
	}
	lock, err := state.AcquireLock(a.Paths.StateDir, "stop")
	if err != nil {
		return StopResult{}, err
	}
	defer lock.Release()

	if _, err := a.reconcilePendingLocked(ctx); err != nil {
		return StopResult{}, err
	}

	record, err := state.Load(a.Paths.StateDir)
	if err != nil {
		return StopResult{}, err
	}
	result := StopResult{AlreadyStopped: true}
	if record.Deployment != nil {
		result.Provider = record.Deployment.Provider
		result.Generation = record.Deployment.Generation
	}

	stoppedAny := false
	var processErr error
	pendingSaved := false
	if record.Instance != nil {
		inst := instanceFromState(record.Instance)
		_, checkErr := a.Process.Check(inst)
		switch {
		case checkErr == nil:
			if platform.NeedsElevation(inst.UID) {
				if err := a.Process.Authenticate(ctx); err != nil {
					processErr = fmt.Errorf("authenticate elevation to stop owned process %d: %w; recovery evidence retained; run 'mio doctor' then 'mio recover'", inst.PID, err)
					break
				}
			}
			stopPending := state.Pending{
				Version:           state.Version,
				Operation:         "stop",
				Phase:             "stopping",
				WasRunning:        true,
				Previous:          result.Generation,
				PreviousProvider:  result.Provider,
				PreviousSelection: record.SelectedProvider,
				Instance:          instanceToState(inst),
			}
			if err := a.savePending(stopPending); err != nil {
				return result, fmt.Errorf("persist stop intent: %w", err)
			}
			pendingSaved = true
			stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			stopErr := a.Process.Stop(stopCtx, inst)
			cancel()
			if stopErr != nil && !errors.Is(stopErr, mihomo.ErrProcessExited) {
				processErr = fmt.Errorf("stop owned process %d: %w; recovery evidence retained; run 'mio doctor' then 'mio recover'", inst.PID, stopErr)
			} else {
				stoppedAny = true
			}
		case errors.Is(checkErr, mihomo.ErrProcessExited):
			// Stale evidence is reconciled below.
		case errors.Is(checkErr, mihomo.ErrIdentityMismatch):
			processErr = fmt.Errorf("process conflict: recorded pid %d does not match owned instance identity; refusing to signal foreign process", inst.PID)
		default:
			processErr = fmt.Errorf("inspect recorded instance: %w", checkErr)
		}
	}

	if processErr == nil && record.Instance != nil {
		record.Instance = nil
		if err := a.saveState(record); err != nil {
			processErr = fmt.Errorf("reconcile state after stop: %w; recovery evidence retained; run 'mio doctor' then 'mio recover'", err)
		}
	}

	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	dnsWarnings, dnsErr := a.reconcileRecordedDNS(cleanupCtx)
	cancel()
	result.Warnings = append(result.Warnings, dnsWarnings...)
	if processErr == nil && dnsErr == nil && pendingSaved {
		if err := a.clearPendingState(); err != nil {
			processErr = fmt.Errorf("clear pending state after stop: %w; recovery evidence retained; run 'mio doctor' then 'mio recover'", err)
		}
	}
	if processErr != nil && dnsErr != nil {
		return result, fmt.Errorf("%w; DNS reconciliation failed: %v", processErr, dnsErr)
	}
	if processErr != nil {
		return result, processErr
	}
	if dnsErr != nil {
		return result, fmt.Errorf("reconcile managed DNS: %w", dnsErr)
	}
	result.AlreadyStopped = !stoppedAny
	return result, nil
}
