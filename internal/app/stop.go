package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/GentleTomZerg/mio/internal/mihomo"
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

	record, err := state.Load(a.Paths.StateDir)
	if err != nil {
		return StopResult{}, err
	}
	pending, pendingExists, err := state.LoadPending(a.Paths.StateDir)
	if err != nil {
		return StopResult{}, err
	}
	result := StopResult{AlreadyStopped: true}
	if record.Deployment != nil {
		result.Provider = record.Deployment.Provider
		result.Generation = record.Deployment.Generation
	}

	type candidate struct {
		inst mihomo.Instance
		pid  int
	}
	byPID := make(map[int]candidate)
	if record.Instance != nil {
		inst := instanceFromState(record.Instance)
		byPID[inst.PID] = candidate{inst: inst, pid: inst.PID}
	}
	if pendingExists && pending.Instance != nil {
		inst := instanceFromState(pending.Instance)
		if _, exists := byPID[inst.PID]; !exists {
			byPID[inst.PID] = candidate{inst: inst, pid: inst.PID}
		}
	}
	candidates := make([]candidate, 0, len(byPID))
	for _, c := range byPID {
		candidates = append(candidates, c)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].pid < candidates[j].pid })

	stoppedAny := false
	var processErr error
	for _, candidate := range candidates {
		_, checkErr := a.Process.Check(candidate.inst)
		switch {
		case checkErr == nil:
			stopPending := state.Pending{
				Version:           state.Version,
				Operation:         "stop",
				Phase:             "stopping",
				WasRunning:        true,
				Previous:          result.Generation,
				PreviousProvider:  result.Provider,
				PreviousSelection: record.SelectedProvider,
				Instance:          instanceToState(candidate.inst),
			}
			if err := state.SavePending(a.Paths.StateDir, stopPending); err != nil {
				processErr = err
				break
			}
			pendingExists = true
			stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			stopErr := a.Process.Stop(stopCtx, candidate.inst)
			cancel()
			if stopErr != nil {
				processErr = fmt.Errorf("stop owned process %d: %w", candidate.inst.PID, stopErr)
				break
			}
			stoppedAny = true
		case errors.Is(checkErr, mihomo.ErrProcessExited):
			// Stale evidence is reconciled below.
		case errors.Is(checkErr, mihomo.ErrIdentityMismatch):
			processErr = fmt.Errorf("process conflict: recorded pid %d does not match owned instance identity; refusing to signal foreign process", candidate.inst.PID)
		default:
			processErr = fmt.Errorf("inspect recorded instance: %w", checkErr)
		}
		if processErr != nil {
			break
		}
	}

	if processErr == nil && record.Instance != nil {
		record.Instance = nil
		if err := state.Save(a.Paths.StateDir, record); err != nil {
			processErr = fmt.Errorf("reconcile state after stop: %w", err)
		}
	}
	if processErr == nil && pendingExists {
		referenced := make(map[string]struct{})
		if record.Deployment != nil && record.Deployment.Generation != "" {
			referenced[record.Deployment.Generation] = struct{}{}
		}
		if record.PreviousGeneration != "" {
			referenced[record.PreviousGeneration] = struct{}{}
		}
		if pending.Candidate != "" {
			if _, ok := referenced[pending.Candidate]; !ok {
				_ = state.RemoveGeneration(a.Paths.StateDir, pending.Candidate)
			}
		}
	}

	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	dnsWarnings, dnsErr := a.reconcileRecordedDNS(cleanupCtx)
	cancel()
	result.Warnings = append(result.Warnings, dnsWarnings...)
	if processErr == nil && dnsErr == nil && (pendingExists || stoppedAny) {
		if err := state.ClearPending(a.Paths.StateDir); err != nil {
			processErr = fmt.Errorf("clear pending state after stop: %w", err)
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
