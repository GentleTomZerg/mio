package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/state"
)

// ProcessLocator is an optional process adapter capability. Recovery uses it
// to recognize a child launched just before a crash prevented recording its
// observed identity.
type ProcessLocator interface {
	Locate(ctx context.Context, runtimePath string) ([]mihomo.Instance, error)
}

// RecoveryResult describes one reconciliation pass over durable pending work.
type RecoveryResult struct {
	Recovered bool     `json:"recovered"`
	Operation string   `json:"operation,omitempty"`
	Action    string   `json:"action,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
}

// Recover reconciles an interrupted operation from recorded evidence.
func (a *App) Recover(ctx context.Context) error {
	_, err := a.RecoverDetailed(ctx)
	return err
}

// RecoverDetailed reconciles pending work and reports what was observed and
// performed. A clean system succeeds without touching durable state.
func (a *App) RecoverDetailed(ctx context.Context) (RecoveryResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, exists, err := state.LoadPending(a.Paths.StateDir); err != nil {
		return RecoveryResult{}, err
	} else if !exists {
		return RecoveryResult{}, nil
	}
	lock, err := state.AcquireLock(a.Paths.StateDir, "recover")
	if err != nil {
		return RecoveryResult{}, err
	}
	defer lock.Release()
	return a.reconcilePendingLocked(ctx)
}

func (a *App) reconcilePendingLocked(ctx context.Context) (RecoveryResult, error) {
	pending, exists, err := state.LoadPending(a.Paths.StateDir)
	if err != nil {
		return RecoveryResult{}, err
	}
	if !exists {
		return RecoveryResult{}, nil
	}
	return a.recoverPending(ctx, pending)
}

func (a *App) recoverPending(ctx context.Context, pending state.Pending) (RecoveryResult, error) {
	if pending.Operation == "" {
		return a.recoveryUnresolved(ctx, pending, fmt.Errorf("pending intent has no operation"))
	}
	switch pending.Operation {
	case "stop":
		return a.recoverStopPending(ctx, pending)
	case operationStart, operationSwitch, operationRestart:
		return a.recoverActivationPending(ctx, pending)
	default:
		return a.recoveryUnresolved(ctx, pending, fmt.Errorf("pending intent has unknown operation %q", pending.Operation))
	}
}

func pendingLaunches(pending state.Pending) bool {
	switch pending.Operation {
	case operationStart, operationRestart:
		return true
	case operationSwitch:
		return pending.WasRunning
	default:
		return false
	}
}

func pendingActivatedCandidate(pending state.Pending) bool {
	return pendingLaunchPhase(pending) || pending.Instance != nil
}

func pendingLaunchPhase(pending state.Pending) bool {
	switch pending.Phase {
	case "launching", "activating", "committing":
		return true
	default:
		return false
	}
}

func sameStoredInstance(a, b *state.Instance) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.PID != b.PID || a.StartToken != b.StartToken || a.Executable != b.Executable || a.UID != b.UID {
		return false
	}
	if len(a.Arguments) != len(b.Arguments) {
		return false
	}
	for i := range a.Arguments {
		if a.Arguments[i] != b.Arguments[i] {
			return false
		}
	}
	return true
}

func (a *App) pendingCommitted(record state.Record, pending state.Pending) bool {
	if pending.Operation == "stop" || pending.Candidate == "" || record.Deployment == nil {
		return false
	}
	if record.Deployment.Generation != pending.Candidate {
		return false
	}
	if pending.CandidateProvider != "" && record.Deployment.Provider != pending.CandidateProvider {
		return false
	}
	switch pending.Operation {
	case operationSwitch:
		if pending.IntendedSelection != "" && record.SelectedProvider != pending.IntendedSelection {
			return false
		}
	default:
		if pending.PreviousSelection != "" && record.SelectedProvider != pending.PreviousSelection {
			return false
		}
	}
	if pending.Instance != nil {
		if !sameStoredInstance(record.Instance, pending.Instance) {
			return false
		}
	}
	if !pendingLaunches(pending) && record.Instance != nil {
		return false
	}
	return true
}

func (a *App) finishCommittedRecovery(record state.Record, pending state.Pending) (RecoveryResult, error) {
	if err := a.clearPendingState(); err != nil {
		return RecoveryResult{Recovered: true, Operation: pending.Operation},
			fmt.Errorf("recover %s operation: deployment generation %s remains committed but clearing pending state failed: %w; run 'mio doctor' then 'mio recover'", pending.Operation, pending.Candidate, err)
	}
	keep := committedKeep(pending.Candidate, record.PreviousGeneration)
	if pending.Previous != "" && !containsString(keep, pending.Previous) {
		keep = append(keep, pending.Previous)
	}
	_ = state.PruneGenerations(a.Paths.StateDir, keep...)
	action := fmt.Sprintf("confirmed committed deployment generation %s and cleared pending journal", pending.Candidate)
	if pending.Operation == operationSwitch && pending.IntendedSelection != "" {
		action = fmt.Sprintf("confirmed committed selection %s and deployment generation %s and cleared pending journal", pending.IntendedSelection, pending.Candidate)
	}
	return RecoveryResult{Recovered: true, Operation: pending.Operation, Action: action}, nil
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func (a *App) recoverActivationPending(ctx context.Context, pending state.Pending) (RecoveryResult, error) {
	record, err := state.Load(a.Paths.StateDir)
	if err != nil {
		return RecoveryResult{}, err
	}
	if a.pendingCommitted(record, pending) {
		return a.finishCommittedRecovery(record, pending)
	}

	candidates, located, locateErr := a.pendingCandidateInstances(ctx, pending)
	if locateErr != nil {
		return a.recoveryUnresolved(ctx, pending, locateErr)
	}
	if len(candidates) > 1 {
		return a.recoveryUnresolved(ctx, pending, fmt.Errorf("candidate generation %s matches %d live processes; refusing to choose one", pending.Candidate, len(candidates)))
	}
	var candidate *mihomo.Instance
	if len(candidates) == 1 {
		inst := candidates[0]
		candidate = &inst
	}
	if located && candidate != nil {
		pending.Instance = instanceToState(*candidate)
		if err := a.savePending(pending); err != nil {
			return a.recoveryUnresolved(ctx, pending, fmt.Errorf("persist observed candidate identity for generation %s: %w", pending.Candidate, err))
		}
	}

	if candidate != nil {
		class, inspectErr := a.inspectStoredInstance(*pending.Instance)
		switch class {
		case instanceAmbiguous:
			return a.recoveryUnresolved(ctx, pending, fmt.Errorf("candidate provider %s (generation %s) ownership is ambiguous: %w", pending.CandidateProvider, pending.Candidate, inspectErr))
		case instanceRunning:
			if pending.WasRunning {
				if err := a.stopRecoveryCandidate(ctx, pending, *candidate); err != nil {
					return a.recoveryUnresolved(ctx, pending, err)
				}
				return a.recoverReplacementPrevious(ctx, pending, record)
			}
			if err := a.stopRecoveryCandidate(ctx, pending, *candidate); err != nil {
				return a.recoveryUnresolved(ctx, pending, err)
			}
			return a.finishFailedStartRecovery(ctx, pending, record)
		case instanceExited:
			if pending.WasRunning {
				return a.recoverReplacementPrevious(ctx, pending, record)
			}
			return a.finishFailedStartRecovery(ctx, pending, record)
		}
	}

	// No candidate identity is available. The launch may not have happened.
	if pending.WasRunning {
		return a.recoverPreviousBeforeReplacement(ctx, pending, record)
	}
	if !pendingLaunches(pending) || pending.Phase == "prepared" || pending.Phase == "replacing" || pending.Phase == "launching" {
		return a.finishNoLiveChangesRecovery(ctx, pending, record)
	}
	return a.recoveryUnresolved(ctx, pending, fmt.Errorf("candidate provider %s (generation %s) has no recorded identity for phase %q", pending.CandidateProvider, pending.Candidate, pending.Phase))
}

func (a *App) pendingCandidateInstances(ctx context.Context, pending state.Pending) ([]mihomo.Instance, bool, error) {
	if pending.Instance != nil {
		return []mihomo.Instance{instanceFromState(pending.Instance)}, false, nil
	}
	if !pendingLaunches(pending) || !pendingLaunchPhase(pending) {
		return nil, false, nil
	}
	locator, ok := a.Process.(ProcessLocator)
	if !ok {
		return nil, false, nil
	}
	runtimePath, err := state.RuntimePath(a.Paths.StateDir, pending.Candidate)
	if err != nil {
		return nil, false, err
	}
	matches, err := locator.Locate(ctx, runtimePath)
	if err != nil {
		return nil, false, fmt.Errorf("locate candidate generation %s: %w", pending.Candidate, err)
	}
	return matches, true, nil
}

type instanceClass int

const (
	instanceRunning instanceClass = iota
	instanceExited
	instanceAmbiguous
)

func (a *App) inspectStoredInstance(inst state.Instance) (instanceClass, error) {
	_, err := a.Process.Check(instanceFromState(&inst))
	switch {
	case err == nil:
		return instanceRunning, nil
	case errors.Is(err, mihomo.ErrProcessExited):
		return instanceExited, nil
	default:
		return instanceAmbiguous, err
	}
}

func (a *App) stopRecoveryCandidate(ctx context.Context, pending state.Pending, inst mihomo.Instance) error {
	timeout := a.recoveryTimeout()
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	err := a.Process.Stop(stopCtx, inst)
	if err == nil || errors.Is(err, mihomo.ErrProcessExited) {
		return nil
	}
	return fmt.Errorf("stop candidate provider %s (generation %s) pid %d: %w", pending.CandidateProvider, pending.Candidate, inst.PID, err)
}

func (a *App) recoveryTimeout() time.Duration {
	timeout := 10 * time.Second
	if startup := a.Preferences.Health.StartupTimeout; startup > 0 {
		timeout = startup + 10*time.Second
	}
	return timeout
}

func (a *App) finishNoLiveChangesRecovery(ctx context.Context, pending state.Pending, record state.Record) (RecoveryResult, error) {
	if err := a.clearPendingState(); err != nil {
		return RecoveryResult{Recovered: true, Operation: pending.Operation},
			fmt.Errorf("recover %s operation: no live changes were made but clearing pending state failed: %w; run 'mio doctor' then 'mio recover'", pending.Operation, err)
	}
	if pending.Candidate != "" && !generationReferenced(record, pending.Candidate) {
		_ = state.RemoveGeneration(a.Paths.StateDir, pending.Candidate)
	}
	action := "no live changes observed; kept previous deployment and selection and discarded candidate"
	if pending.Operation == operationSwitch && !pending.WasRunning {
		action = "no live changes observed; kept previous selection and deployment and discarded candidate"
	}
	return RecoveryResult{Recovered: true, Operation: pending.Operation, Action: action}, nil
}

func generationReferenced(record state.Record, generation string) bool {
	if record.Deployment != nil && record.Deployment.Generation == generation {
		return true
	}
	return record.PreviousGeneration == generation
}

func (a *App) recoverPreviousBeforeReplacement(ctx context.Context, pending state.Pending, record state.Record) (RecoveryResult, error) {
	if record.Instance != nil {
		class, inspectErr := a.inspectStoredInstance(*record.Instance)
		switch class {
		case instanceRunning:
			return a.finishNoLiveChangesRecovery(ctx, pending, record)
		case instanceAmbiguous:
			return a.recoveryUnresolved(ctx, pending, fmt.Errorf("previous provider %s (generation %s) ownership is ambiguous: %w", pending.PreviousProvider, pending.Previous, inspectErr))
		case instanceExited:
			return a.recoverReplacementPrevious(ctx, pending, record)
		}
	}
	return a.recoverReplacementPrevious(ctx, pending, record)
}

func (a *App) recoverReplacementPrevious(ctx context.Context, pending state.Pending, record state.Record) (RecoveryResult, error) {
	prevGen := pending.Previous
	prevProvider := pending.PreviousProvider
	if record.Deployment != nil {
		if prevGen == "" {
			prevGen = record.Deployment.Generation
		}
		if prevProvider == "" {
			prevProvider = record.Deployment.Provider
		}
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.recoveryTimeout())
	defer cancel()

	var previous mihomo.Instance
	havePrevious := false
	if record.Instance != nil {
		class, inspectErr := a.inspectStoredInstance(*record.Instance)
		switch class {
		case instanceAmbiguous:
			return a.recoveryUnresolved(ctx, pending, fmt.Errorf("previous provider %s (generation %s) ownership is ambiguous: %w", prevProvider, prevGen, inspectErr))
		case instanceRunning:
			previous = instanceFromState(record.Instance)
			havePrevious = true
			if err := a.verifyPreviousDeployment(cleanupCtx, prevProvider, prevGen, previous); err != nil {
				return a.recoveryUnresolved(ctx, pending, fmt.Errorf("verify previous deployment: %w", err))
			}
		case instanceExited:
		}
	}
	if !havePrevious {
		if prevGen == "" || prevProvider == "" {
			return a.recoveryUnresolved(ctx, pending, fmt.Errorf("previous deployment generation or provider is not recorded"))
		}
		runtimePath, err := state.RuntimePath(a.Paths.StateDir, prevGen)
		if err != nil {
			return a.recoveryUnresolved(ctx, pending, fmt.Errorf("resolve previous generation %s: %w", prevGen, err))
		}
		inst, err := a.Process.Launch(cleanupCtx, runtimePath)
		if err != nil {
			return a.recoveryUnresolved(ctx, pending, fmt.Errorf("reactivate previous provider %s (generation %s): launch failed: %w", prevProvider, prevGen, err))
		}
		if err := a.verifyPreviousDeployment(cleanupCtx, prevProvider, prevGen, inst); err != nil {
			stopErr := a.Process.Stop(cleanupCtx, inst)
			if stopErr != nil && !errors.Is(stopErr, mihomo.ErrProcessExited) {
				return a.recoveryUnresolved(ctx, pending, fmt.Errorf("reactivate previous provider %s (generation %s): verify failed: %w; stop unhealthy previous failed: %v", prevProvider, prevGen, err, stopErr))
			}
			return a.recoveryUnresolved(ctx, pending, fmt.Errorf("reactivate previous provider %s (generation %s): verify failed: %w", prevProvider, prevGen, err))
		}
		previous = inst
		havePrevious = true
	}

	newRecord := record
	if newRecord.Version == 0 {
		newRecord.Version = state.Version
	}
	newRecord.Instance = instanceToState(previous)
	if !sameStoredInstance(record.Instance, newRecord.Instance) {
		if err := a.saveState(newRecord); err != nil {
			stopErr := a.Process.Stop(cleanupCtx, previous)
			if stopErr != nil && !errors.Is(stopErr, mihomo.ErrProcessExited) {
				return a.recoveryUnresolved(ctx, pending, fmt.Errorf("persist reactivated previous instance: %w; stop untracked previous failed: %v", err, stopErr))
			}
			return a.recoveryUnresolved(ctx, pending, fmt.Errorf("persist reactivated previous instance: %w", err))
		}
	}
	warnings, dnsErr := a.recoveryDNSForPrevious(cleanupCtx, pending)
	if dnsErr != nil {
		return a.recoveryUnresolved(ctx, pending, fmt.Errorf("restore managed DNS for previous deployment: %w", dnsErr))
	}
	if err := a.clearPendingState(); err != nil {
		return RecoveryResult{Recovered: true, Operation: pending.Operation, Warnings: warnings},
			fmt.Errorf("recover %s operation: rolled back to previous provider %s (generation %s) but clearing pending state failed: %w; run 'mio doctor' then 'mio recover'", pending.Operation, prevProvider, prevGen, err)
	}
	keep := make([]string, 0, 2)
	if prevGen != "" {
		keep = append(keep, prevGen)
	}
	if record.PreviousGeneration != "" && !containsString(keep, record.PreviousGeneration) {
		keep = append(keep, record.PreviousGeneration)
	}
	_ = state.PruneGenerations(a.Paths.StateDir, keep...)
	return RecoveryResult{
		Recovered: true,
		Operation: pending.Operation,
		Action:    fmt.Sprintf("rolled back uncommitted replacement: reactivated and verified previous provider %s (generation %s), preserved selection %s", prevProvider, prevGen, record.SelectedProvider),
		Warnings:  warnings,
	}, nil
}

func (a *App) finishFailedStartRecovery(ctx context.Context, pending state.Pending, record state.Record) (RecoveryResult, error) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.recoveryTimeout())
	defer cancel()
	var warnings []string
	if pendingActivatedCandidate(pending) {
		dnsWarnings, dnsErr := a.reconcileRecordedDNS(cleanupCtx)
		warnings = append(warnings, dnsWarnings...)
		if dnsErr != nil {
			return RecoveryResult{Operation: pending.Operation, Warnings: warnings},
				fmt.Errorf("recover failed start for provider %s (generation %s): candidate stopped but restoring managed DNS failed: %w; recovery evidence retained; run 'mio doctor' then 'mio recover'", pending.CandidateProvider, pending.Candidate, dnsErr)
		}
	}
	if err := a.clearPendingState(); err != nil {
		return RecoveryResult{Recovered: true, Operation: pending.Operation, Warnings: warnings},
			fmt.Errorf("recover failed start for provider %s (generation %s): candidate stopped but clearing pending state failed: %w; run 'mio doctor' then 'mio recover'", pending.CandidateProvider, pending.Candidate, err)
	}
	if pending.Candidate != "" && !generationReferenced(record, pending.Candidate) {
		_ = state.RemoveGeneration(a.Paths.StateDir, pending.Candidate)
	}
	return RecoveryResult{
		Recovered: true,
		Operation: pending.Operation,
		Action:    fmt.Sprintf("failed first start stopped verified candidate %s (generation %s), restored owned DNS and left stopped", pending.CandidateProvider, pending.Candidate),
		Warnings:  warnings,
	}, nil
}

func (a *App) recoveryDNSForPrevious(ctx context.Context, pending state.Pending) ([]string, error) {
	if pending.PreviousDNSOwned {
		if a.Preferences.DNS.Manage {
			warnings, _, err := a.applyManagedDNS(ctx)
			return warnings, err
		}
		return nil, nil
	}
	if pendingActivatedCandidate(pending) {
		return a.reconcileRecordedDNS(ctx)
	}
	return nil, nil
}

func (a *App) recoveryUnresolved(ctx context.Context, pending state.Pending, cause error) (RecoveryResult, error) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.recoveryTimeout())
	defer cancel()
	warnings, dnsErr := a.reconcileRecordedDNS(cleanupCtx)
	action := fmt.Sprintf("recover %s operation unresolved", pending.Operation)
	if pending.Candidate != "" {
		action += fmt.Sprintf(" for candidate generation %s", pending.Candidate)
	}
	err := fmt.Errorf("%s: %w; recovery evidence and generations preserved; run 'mio doctor' then 'mio recover'", action, cause)
	if dnsErr != nil {
		err = fmt.Errorf("%w; safe DNS restoration failed: %v; DNS ownership evidence retained", err, dnsErr)
	}
	if len(warnings) > 0 {
		err = fmt.Errorf("%w; %s", err, strings.Join(warnings, "; "))
	}
	return RecoveryResult{Operation: pending.Operation, Warnings: warnings}, err
}

func (a *App) recoverStopPending(ctx context.Context, pending state.Pending) (RecoveryResult, error) {
	record, err := state.Load(a.Paths.StateDir)
	if err != nil {
		return RecoveryResult{}, err
	}
	instances := make([]state.Instance, 0, 2)
	if record.Instance != nil {
		instances = append(instances, *record.Instance)
	}
	if pending.Instance != nil && !hasStoredInstance(instances, *pending.Instance) {
		instances = append(instances, *pending.Instance)
	}
	stopped := 0
	for _, candidate := range instances {
		class, inspectErr := a.inspectStoredInstance(candidate)
		switch class {
		case instanceAmbiguous:
			return a.recoveryUnresolved(ctx, pending, fmt.Errorf("stop recorded pid %d ownership is ambiguous: %w", candidate.PID, inspectErr))
		case instanceRunning:
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.recoveryTimeout())
			stopErr := a.Process.Stop(cleanupCtx, instanceFromState(&candidate))
			cancel()
			if stopErr != nil && !errors.Is(stopErr, mihomo.ErrProcessExited) {
				return a.recoveryUnresolved(ctx, pending, fmt.Errorf("complete interrupted stop for owned process %d: %w", candidate.PID, stopErr))
			}
			stopped++
		case instanceExited:
		}
	}
	var stateErr error
	if record.Instance != nil {
		record.Instance = nil
		if err := a.saveState(record); err != nil {
			stateErr = fmt.Errorf("reconcile state after interrupted stop: %w", err)
		}
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.recoveryTimeout())
	dnsWarnings, dnsErr := a.reconcileRecordedDNS(cleanupCtx)
	cancel()
	if stateErr != nil && dnsErr != nil {
		return RecoveryResult{Operation: pending.Operation, Warnings: dnsWarnings},
			fmt.Errorf("recover stop operation failed: %w; DNS reconciliation failed: %v; recovery evidence retained; run 'mio doctor' then 'mio recover'", stateErr, dnsErr)
	}
	if stateErr != nil {
		return RecoveryResult{Operation: pending.Operation, Warnings: dnsWarnings},
			fmt.Errorf("recover stop operation: %w; recovery evidence retained; run 'mio doctor' then 'mio recover'", stateErr)
	}
	if dnsErr != nil {
		return RecoveryResult{Operation: pending.Operation, Warnings: dnsWarnings},
			fmt.Errorf("recover stop operation: reconcile managed DNS: %w; ownership evidence retained; run 'mio doctor' then 'mio recover'", dnsErr)
	}
	if err := a.clearPendingState(); err != nil {
		return RecoveryResult{Recovered: true, Operation: pending.Operation, Warnings: dnsWarnings},
			fmt.Errorf("recover stop operation: completed stop but clearing pending state failed: %w; run 'mio doctor' then 'mio recover'", err)
	}
	action := "completed interrupted stop and reconciled managed DNS"
	if stopped > 0 {
		action = fmt.Sprintf("completed interrupted stop, stopped %d verified owned process(es) and reconciled managed DNS", stopped)
	}
	return RecoveryResult{Recovered: true, Operation: pending.Operation, Action: action, Warnings: dnsWarnings}, nil
}

func hasStoredInstance(instances []state.Instance, candidate state.Instance) bool {
	for i := range instances {
		if sameStoredInstance(&instances[i], &candidate) {
			return true
		}
	}
	return false
}
