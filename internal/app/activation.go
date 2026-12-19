package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
	"github.com/GentleTomZerg/mio/internal/subscription"
)

// activationPrevious captures the committed deployment and live identity before
// one activation mutates the owned process.
type activationPrevious struct {
	Record      state.Record
	Generation  string
	Provider    string
	Selection   string
	Running     bool
	Instance    mihomo.Instance
	HasInstance bool
}

// activationRequest describes one prepare -> pending -> replace -> health ->
// commit activation shared by start and switch.
type activationRequest struct {
	Operation         string
	Provider          config.Provider
	IntendedSelection string
	CommitSelection   bool
	Launch            bool
	Replace           bool
	Previous          activationPrevious
}

// activationResult reports the committed deployment after one activation.
type activationResult struct {
	Provider           string
	Generation         string
	PreviousGeneration string
	Instance           mihomo.Instance
	Checks             []health.CheckResult
	Warnings           []string
	Running            bool
}

type preparedActivation struct {
	generation   string
	runtimePath  string
	provider     config.Provider
	snapshot     subscription.Snapshot
	endpoints    config.Endpoints
	requirements config.RuntimeRequirements
	warnings     []string
}

type verificationResult struct {
	checks              []health.CheckResult
	warnings            []string
	dnsOwnershipChanged bool
	dnsApplyErr         error
	failure             error
}

func (a *App) healthTarget(ctx context.Context, endpoints config.Endpoints, providerName string, inst mihomo.Instance, timeout time.Duration) health.Target {
	return health.Target{
		ControllerURL:    endpoints.ControllerURL(),
		ControllerSecret: endpoints.ControllerSecret,
		Provider:         providerName,
		ProxyURL:         endpoints.ProxyURL(),
		Probes:           a.Preferences.Health.Probes,
		ProbeTimeout:     a.Preferences.Health.ProbeTimeout,
		Deadline:         a.healthDeadline(ctx, timeout),
		Dashboard:        endpoints.Dashboard,
		ProcessCheck: func(checkCtx context.Context) error {
			_, checkErr := a.Process.Check(inst)
			return checkErr
		},
	}
}

func buildCommittedRecord(req activationRequest, generation string, inst *mihomo.Instance) state.Record {
	record := req.Previous.Record
	if record.Version == 0 {
		record.Version = state.Version
	}
	if req.CommitSelection {
		record.SelectedProvider = req.IntendedSelection
	}
	record.Deployment = &state.Deployment{Provider: req.Provider.Name, Generation: generation}
	record.PreviousGeneration = req.Previous.Generation
	if inst != nil {
		record.Instance = instanceToState(*inst)
	} else {
		record.Instance = nil
	}
	return record
}

func committedKeep(generation, previousGeneration string) []string {
	keep := []string{generation}
	if previousGeneration != "" && previousGeneration != generation {
		keep = append(keep, previousGeneration)
	}
	return keep
}

func (a *App) prepareCandidate(ctx context.Context, provider config.Provider) (preparedActivation, error) {
	base, err := config.LoadBase(filepath.Join(a.Paths.ConfigDir, "base.yaml"))
	if err != nil {
		return preparedActivation{}, err
	}
	snapshot, err := a.ensureSubscription(ctx, provider)
	if err != nil {
		return preparedActivation{}, err
	}
	built, err := config.Build(config.BuildInput{
		Base:         base,
		Subscription: snapshot.Node,
		Provider:     provider,
	})
	if err != nil {
		return preparedActivation{}, err
	}
	warnings := snapshotWarnings(snapshot)
	warnings = append(warnings, built.ImportWarnings()...)
	endpoints, err := config.DeriveEndpoints(built.Runtime)
	if err != nil {
		return preparedActivation{}, err
	}
	requirements, err := config.DeriveRequirements(built.Runtime)
	if err != nil {
		return preparedActivation{}, err
	}
	generation, runtimePath, err := state.AllocateGeneration(a.Paths.StateDir, built.Runtime)
	if err != nil {
		return preparedActivation{}, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = state.RemoveGeneration(a.Paths.StateDir, generation)
		}
	}()
	if err := a.Process.Validate(ctx, runtimePath); err != nil {
		return preparedActivation{}, fmt.Errorf("validate runtime: %w", err)
	}
	cleanup = false
	return preparedActivation{
		generation:   generation,
		runtimePath:  runtimePath,
		provider:     provider,
		snapshot:     snapshot,
		endpoints:    endpoints,
		requirements: requirements,
		warnings:     warnings,
	}, nil
}

// activate is the single activation core used by start, restart and switch. It prepares
// a candidate, persists intent, optionally replaces the owned process, verifies
// health and atomically commits deployment (and intended selection when asked).
func (a *App) activate(ctx context.Context, req activationRequest) (activationResult, error) {
	previousDNSExists := false
	if req.Replace {
		_, exists, err := state.LoadDNS(a.Paths.StateDir)
		if err != nil {
			return activationResult{}, activationFailure(req, "preparation", fmt.Errorf("prepare provider %s: inspect DNS ownership: %w", req.Provider.Name, err), prepareRecovery(req))
		}
		previousDNSExists = exists
	}

	cand, err := a.prepareCandidate(ctx, req.Provider)
	if err != nil {
		if usesOperationFailureReport(req) {
			return activationResult{}, activationFailure(req, "preparation", fmt.Errorf("prepare provider %s: %w", req.Provider.Name, err), prepareRecovery(req))
		}
		return activationResult{}, fmt.Errorf("prepare provider %s: %w", req.Provider.Name, err)
	}
	cleanupCandidate := true
	defer func() {
		if cleanupCandidate {
			_ = state.RemoveGeneration(a.Paths.StateDir, cand.generation)
		}
	}()

	if err := a.authenticateActivation(ctx, req, cand); err != nil {
		cause := fmt.Errorf("authenticate elevation for provider %s: %w", req.Provider.Name, err)
		if usesOperationFailureReport(req) {
			return activationResult{}, activationFailure(req, "authentication", cause, prepareRecovery(req))
		}
		return activationResult{}, cause
	}

	pending := state.Pending{
		Version:           state.Version,
		Operation:         req.Operation,
		Phase:             "prepared",
		WasRunning:        req.Previous.Running,
		Previous:          req.Previous.Generation,
		PreviousProvider:  req.Previous.Provider,
		PreviousSelection: req.Previous.Selection,
		PreviousDNSOwned:  previousDNSExists,
		Candidate:         cand.generation,
		CandidateProvider: req.Provider.Name,
		IntendedSelection: req.IntendedSelection,
	}
	if err := a.savePending(pending); err != nil {
		cause := fmt.Errorf("prepare provider %s: persist pending intent: %w", req.Provider.Name, err)
		if usesOperationFailureReport(req) {
			return activationResult{}, activationFailure(req, "preparation", cause, prepareRecovery(req))
		}
		return activationResult{}, cause
	}
	clearPending := func() {
		_ = a.clearPendingState()
	}

	if !req.Launch {
		pending.Phase = "committing"
		if err := a.savePending(pending); err != nil {
			clearPending()
			cause := fmt.Errorf("persist pending commit intent: %w", err)
			if usesOperationFailureReport(req) {
				return activationResult{}, activationFailure(req, "commit", cause, stoppedRecovery(req))
			}
			return activationResult{}, cause
		}
		newRecord := buildCommittedRecord(req, cand.generation, nil)
		if err := a.saveState(newRecord); err != nil {
			clearPending()
			cause := fmt.Errorf("commit deployment and selection: %w", err)
			if usesOperationFailureReport(req) {
				return activationResult{}, activationFailure(req, "commit", cause, stoppedRecovery(req))
			}
			return activationResult{}, cause
		}
		cleanupCandidate = false
		if err := a.clearPendingState(); err != nil {
			if usesOperationFailureReport(req) {
				return activationResult{}, activationCleanupFailure(req, committedOutcome(req, cand.generation), err)
			}
			return activationResult{}, fmt.Errorf("%s provider %s committed but failed to clear pending state: %w", req.Operation, req.Provider.Name, err)
		}
		_ = state.PruneGenerations(a.Paths.StateDir, committedKeep(cand.generation, req.Previous.Generation)...)
		return activationResult{
			Provider:           req.Provider.Name,
			Generation:         cand.generation,
			PreviousGeneration: req.Previous.Generation,
			Warnings:           cand.warnings,
		}, nil
	}

	if req.Replace {
		pending.Phase = "replacing"
		if err := a.savePending(pending); err != nil {
			clearPending()
			cause := fmt.Errorf("persist replace intent: %w", err)
			if usesOperationFailureReport(req) {
				return activationResult{}, activationFailure(req, "activation", cause, runningUnchangedRecovery(req))
			}
			return activationResult{}, cause
		}
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		stopErr := a.Process.Stop(stopCtx, req.Previous.Instance)
		cancel()
		if stopErr != nil {
			stopCause := fmt.Errorf("stop previous provider %s (generation %s): %w", req.Previous.Provider, req.Previous.Generation, stopErr)
			_, checkErr := a.Process.Check(req.Previous.Instance)
			switch {
			case checkErr == nil:
				clearPending()
				if usesOperationFailureReport(req) {
					return activationResult{}, activationFailure(req, "activation", stopCause, fmt.Sprintf("rollback not required: previous provider %s (generation %s) still serving unchanged", displayProvider(req.Previous.Provider), req.Previous.Generation))
				}
				return activationResult{}, stopCause
			case errors.Is(checkErr, mihomo.ErrProcessExited):
				if usesOperationFailureReport(req) {
					cleanupCandidate = false
					return activationResult{}, a.recoverRunningReplacement(ctx, req, cand, previousDNSExists, nil, nil, "activation", stopCause)
				}
				return activationResult{}, stopCause
			default:
				cleanupCandidate = false
				dnsErr := a.safeRestoreDNS()
				rollbackErr := fmt.Errorf("inspect previous process after failed stop: %w", checkErr)
				if dnsErr != nil {
					rollbackErr = fmt.Errorf("%w; safe DNS restoration: %w", rollbackErr, dnsErr)
				}
				if usesOperationFailureReport(req) {
					return activationResult{}, activationDoubleFailure(req, "activation", stopCause, rollbackErr)
				}
				return activationResult{}, fmt.Errorf("%w (%v)", stopCause, rollbackErr)
			}
		}
	}

	pending.Phase = "launching"
	if err := a.savePending(pending); err != nil {
		cause := fmt.Errorf("persist launch intent: %w", err)
		if req.Replace && usesOperationFailureReport(req) {
			cleanupCandidate = false
			return activationResult{}, a.recoverRunningReplacement(ctx, req, cand, previousDNSExists, nil, nil, "activation", cause)
		}
		clearPending()
		if usesOperationFailureReport(req) {
			return activationResult{}, activationFailure(req, "activation", cause, stoppedFailureRecovery(req))
		}
		return activationResult{}, cause
	}

	inst, err := a.Process.Launch(ctx, cand.runtimePath, mihomo.LaunchOptions{Elevated: cand.requirements.TUN})
	if err != nil {
		cause := fmt.Errorf("launch provider %s: %w", req.Provider.Name, err)
		if req.Replace && usesOperationFailureReport(req) {
			cleanupCandidate = false
			return activationResult{}, a.recoverRunningReplacement(ctx, req, cand, previousDNSExists, nil, nil, "activation", cause)
		}
		clearPending()
		dnsWarnings, dnsErr := a.reconcileStartDNS(verificationResult{})
		if usesOperationFailureReport(req) {
			cause = activationFailure(req, "activation", cause, stoppedFailureRecovery(req))
		}
		return activationResult{}, finishStartEarlyFailure(cause, dnsWarnings, dnsErr, nil)
	}

	pending.Phase = "activating"
	pending.Instance = instanceToState(inst)
	if err := a.savePending(pending); err != nil {
		cause := fmt.Errorf("persist candidate identity: %w", err)
		if req.Replace && usesOperationFailureReport(req) {
			cleanupCandidate = false
			return activationResult{}, a.recoverRunningReplacement(ctx, req, cand, previousDNSExists, &inst, nil, "activation", cause)
		}
		stopErr := a.stopCandidate(inst)
		dnsWarnings, dnsErr := a.reconcileStartDNS(verificationResult{})
		preserve := stopErr != nil || dnsErr != nil
		if preserve {
			cleanupCandidate = false
		} else {
			clearPending()
		}
		if usesOperationFailureReport(req) {
			cause = activationFailure(req, "activation", cause, stoppedFailureRecovery(req))
		}
		result := finishStartEarlyFailure(cause, dnsWarnings, dnsErr, stopErr)
		if preserve {
			result = fmt.Errorf("%w; recovery evidence retained; run 'mio doctor' then 'mio recover'", result)
		}
		return activationResult{}, result
	}

	verification := a.verifyCandidate(ctx, cand, inst)
	if verification.failure != nil {
		if req.Replace && usesOperationFailureReport(req) {
			cleanupCandidate = false
			return activationResult{}, a.recoverRunningReplacement(ctx, req, cand, previousDNSExists, &inst, &verification, "activation", verification.failure)
		}
		stopErr := a.stopCandidate(inst)
		dnsWarnings, restoreErr := a.reconcileStartDNS(verification)
		preserve := stopErr != nil || restoreErr != nil
		if preserve {
			cleanupCandidate = false
		} else {
			clearPending()
		}
		primary := verification.failure
		if usesOperationFailureReport(req) {
			primary = activationFailure(req, "activation", primary, stoppedFailureRecovery(req))
		}
		if restoreErr != nil {
			primary = fmt.Errorf("%w; DNS rollback failed: %v (recovery evidence retained)", primary, restoreErr)
		}
		if len(dnsWarnings) > 0 {
			primary = fmt.Errorf("%w; %s", primary, strings.Join(dnsWarnings, "; "))
		}
		if stopErr != nil {
			primary = combineErrors(primary, stopErr)
		}
		if preserve {
			primary = fmt.Errorf("%w; recovery evidence retained; run 'mio doctor' then 'mio recover'", primary)
		}
		if usesOperationFailureReport(req) {
			return activationResult{}, primary
		}
		if preserve {
			return activationResult{}, primary
		}
		return activationResult{}, fmt.Errorf("%w; candidate stopped, previous deployment unchanged", primary)
	}

	pending.Phase = "committing"
	if err := a.savePending(pending); err != nil {
		cause := fmt.Errorf("persist commit intent: %w", err)
		if req.Replace && usesOperationFailureReport(req) {
			cleanupCandidate = false
			return activationResult{}, a.recoverRunningReplacement(ctx, req, cand, previousDNSExists, &inst, &verification, "commit", cause)
		}
		stopErr := a.stopCandidate(inst)
		dnsWarnings, restoreErr := a.reconcileStartDNS(verification)
		preserve := stopErr != nil || restoreErr != nil
		if preserve {
			cleanupCandidate = false
		} else {
			clearPending()
		}
		primary := cause
		if usesOperationFailureReport(req) {
			primary = activationFailure(req, "commit", cause, stoppedFailureRecovery(req))
		}
		if restoreErr != nil {
			primary = fmt.Errorf("%w; DNS rollback failed: %v (recovery evidence retained)", primary, restoreErr)
		}
		if len(dnsWarnings) > 0 {
			primary = fmt.Errorf("%w; %s", primary, strings.Join(dnsWarnings, "; "))
		}
		primary = combineErrors(primary, stopErr)
		if preserve {
			primary = fmt.Errorf("%w; recovery evidence retained; run 'mio doctor' then 'mio recover'", primary)
		}
		return activationResult{}, primary
	}

	newRecord := buildCommittedRecord(req, cand.generation, &inst)
	if err := a.saveState(newRecord); err != nil {
		cause := fmt.Errorf("commit deployment state: %w", err)
		if req.Replace && usesOperationFailureReport(req) {
			cleanupCandidate = false
			return activationResult{}, a.recoverRunningReplacement(ctx, req, cand, previousDNSExists, &inst, &verification, "commit", cause)
		}
		stopErr := a.stopCandidate(inst)
		dnsWarnings, restoreErr := a.reconcileStartDNS(verification)
		preserve := stopErr != nil || restoreErr != nil
		if preserve {
			cleanupCandidate = false
		} else {
			clearPending()
		}
		primary := cause
		if usesOperationFailureReport(req) {
			primary = activationFailure(req, "commit", cause, stoppedFailureRecovery(req))
		}
		primary = appendDNSWarnings(primary, dnsWarnings)
		if restoreErr != nil {
			primary = fmt.Errorf("%w; DNS rollback failed: %v (recovery evidence retained)", primary, restoreErr)
		}
		primary = combineErrors(primary, stopErr)
		if preserve {
			primary = fmt.Errorf("%w; recovery evidence retained; run 'mio doctor' then 'mio recover'", primary)
		}
		return activationResult{}, primary
	}
	cleanupCandidate = false
	if err := a.clearPendingState(); err != nil {
		if usesOperationFailureReport(req) {
			return activationResult{}, activationCleanupFailure(req, committedOutcome(req, cand.generation), err)
		}
		return activationResult{}, fmt.Errorf("%s provider %s committed but failed to clear pending state: %w", req.Operation, req.Provider.Name, err)
	}
	_ = state.PruneGenerations(a.Paths.StateDir, committedKeep(cand.generation, req.Previous.Generation)...)
	return activationResult{
		Provider:           req.Provider.Name,
		Generation:         cand.generation,
		PreviousGeneration: req.Previous.Generation,
		Instance:           inst,
		Checks:             verification.checks,
		Warnings:           verification.warnings,
		Running:            true,
	}, nil
}

func (a *App) verifyCandidate(ctx context.Context, cand preparedActivation, inst mihomo.Instance) verificationResult {
	target := a.healthTarget(ctx, cand.endpoints, cand.provider.Name, inst, a.Preferences.Health.StartupTimeout)
	result := a.runHealth(ctx, target)
	checks := append([]health.CheckResult{}, result.Checks...)
	if cand.requirements.TUN {
		checks = append(checks, a.tunCheck(ctx, cand.requirements))
	}
	checks = append(checks, buildCacheCheck(cand.provider.Name, cand.provider, true, cand.snapshot, nil, a.now()))
	warnings := warningsFromChecks(checks)
	warnings = append(warnings, cand.warnings...)

	_, preCheckErr := a.Process.Check(inst)
	dnsOwnershipChanged := false
	var dnsApplyErr error
	if result.Healthy() && preCheckErr == nil && !hasFailure(checks) {
		dnsWarnings, ownershipChanged, err := a.applyManagedDNS(ctx)
		dnsOwnershipChanged = ownershipChanged
		dnsApplyErr = err
		warnings = append(warnings, dnsWarnings...)
		if err != nil {
			checks = append(checks, health.CheckResult{Name: "dns", Status: health.StatusFail, Detail: err.Error()})
		} else {
			checks = append(checks, a.dnsCheck(ctx, true))
		}
	} else {
		checks = append(checks, health.CheckResult{Name: "dns", Status: health.StatusInfo, Detail: "not checked (startup checks unavailable)"})
	}

	_, finalCheckErr := a.Process.Check(inst)
	var failure error
	if !result.Healthy() || finalCheckErr != nil || hasFailure(checks) || dnsApplyErr != nil {
		switch {
		case dnsApplyErr != nil:
			failure = fmt.Errorf("startup readiness failed for provider %s: %v", cand.provider.Name, dnsApplyErr)
		case finalCheckErr != nil && !hasFailure(checks):
			failure = fmt.Errorf("startup readiness failed for provider %s: process: %v", cand.provider.Name, finalCheckErr)
		case finalCheckErr != nil:
			failure = fmt.Errorf("startup readiness failed for provider %s: %s; process: %v", cand.provider.Name, describeFailures(checks), finalCheckErr)
		default:
			failure = fmt.Errorf("startup readiness failed for provider %s: %s", cand.provider.Name, describeFailures(checks))
		}
	}
	return verificationResult{
		checks:              checks,
		warnings:            warnings,
		dnsOwnershipChanged: dnsOwnershipChanged,
		dnsApplyErr:         dnsApplyErr,
		failure:             failure,
	}
}

func (a *App) verifyPreviousDeployment(ctx context.Context, providerName, generation string, inst mihomo.Instance) error {
	runtimeData, err := state.ReadRuntime(a.Paths.StateDir, generation)
	if err != nil {
		return fmt.Errorf("read previous generation %s: %w", generation, err)
	}
	endpoints, err := config.DeriveEndpoints(runtimeData)
	if err != nil {
		return fmt.Errorf("derive previous endpoints: %w", err)
	}
	requirements, err := config.DeriveRequirements(runtimeData)
	if err != nil {
		return fmt.Errorf("derive previous requirements: %w", err)
	}
	target := a.healthTarget(ctx, endpoints, providerName, inst, a.Preferences.Health.StartupTimeout)
	result := a.runHealth(ctx, target)
	checks := append([]health.CheckResult{}, result.Checks...)
	if requirements.TUN {
		checks = append(checks, a.tunCheck(ctx, requirements))
	}
	if !result.Healthy() || hasFailure(checks) {
		return fmt.Errorf("previous deployment checks failed: %s", describeFailures(checks))
	}
	if _, err := a.Process.Check(inst); err != nil {
		return fmt.Errorf("previous deployment process check failed: %w", err)
	}
	return nil
}

func (a *App) authenticateActivation(ctx context.Context, req activationRequest, cand preparedActivation) error {
	if !req.Launch || platform.RunningAsRoot() {
		return nil
	}
	needLaunch := cand.requirements.TUN
	needStop := req.Replace && platform.NeedsElevation(req.Previous.Instance.UID)
	if !needLaunch && !needStop {
		return nil
	}
	return a.Process.Authenticate(ctx)
}

func (a *App) launchRuntime(ctx context.Context, runtimePath string) (mihomo.Instance, error) {
	data, err := os.ReadFile(runtimePath)
	if err != nil {
		return mihomo.Instance{}, fmt.Errorf("read runtime for launch: %w", err)
	}
	requirements, err := config.DeriveRequirements(data)
	if err != nil {
		return mihomo.Instance{}, err
	}
	return a.Process.Launch(ctx, runtimePath, mihomo.LaunchOptions{Elevated: requirements.TUN})
}

func (a *App) recoverRunningReplacement(ctx context.Context, req activationRequest, cand preparedActivation, previousDNSExists bool, launched *mihomo.Instance, verification *verificationResult, step string, cause error) error {
	timeout := 10 * time.Second
	if startup := a.Preferences.Health.StartupTimeout; startup > 0 {
		timeout = startup + 10*time.Second
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	if launched != nil {
		stopErr := a.Process.Stop(cleanupCtx, *launched)
		if stopErr != nil && !errors.Is(stopErr, mihomo.ErrProcessExited) {
			rollbackErr := fmt.Errorf("stop candidate provider %s (generation %s): %w", req.Provider.Name, cand.generation, stopErr)
			if dnsErr := a.safeRestoreDNSWithContext(cleanupCtx); dnsErr != nil {
				rollbackErr = fmt.Errorf("%w; safe DNS restoration: %w", rollbackErr, dnsErr)
			}
			return activationDoubleFailure(req, step, cause, rollbackErr)
		}
	}

	prev := req.Previous
	var reactivated mihomo.Instance
	var rollbackErr error
	if prev.Generation == "" || prev.Provider == "" {
		rollbackErr = fmt.Errorf("previous deployment generation or provider is not recorded")
	} else {
		runtimePath, err := state.RuntimePath(a.Paths.StateDir, prev.Generation)
		switch {
		case err != nil:
			rollbackErr = fmt.Errorf("resolve previous generation %s: %w", prev.Generation, err)
		default:
			inst, launchErr := a.launchRuntime(cleanupCtx, runtimePath)
			if launchErr != nil {
				rollbackErr = fmt.Errorf("launch previous provider %s (generation %s): %w", prev.Provider, prev.Generation, launchErr)
				break
			}
			if verifyErr := a.verifyPreviousDeployment(cleanupCtx, prev.Provider, prev.Generation, inst); verifyErr != nil {
				stopErr := a.Process.Stop(cleanupCtx, inst)
				if stopErr != nil && !errors.Is(stopErr, mihomo.ErrProcessExited) {
					rollbackErr = fmt.Errorf("reactivate previous provider %s (generation %s): %w; stop unhealthy previous: %w", prev.Provider, prev.Generation, verifyErr, stopErr)
				} else {
					rollbackErr = fmt.Errorf("reactivate previous provider %s (generation %s): %w", prev.Provider, prev.Generation, verifyErr)
				}
				break
			}
			reactivated = inst
		}
	}
	if rollbackErr != nil {
		if dnsErr := a.safeRestoreDNSWithContext(cleanupCtx); dnsErr != nil {
			rollbackErr = fmt.Errorf("%w; safe DNS restoration: %w", rollbackErr, dnsErr)
		}
		return activationDoubleFailure(req, step, cause, rollbackErr)
	}

	var dnsRollbackErr error
	if previousDNSExists {
		if a.Preferences.DNS.Manage {
			if _, _, err := a.applyManagedDNS(cleanupCtx); err != nil {
				dnsRollbackErr = fmt.Errorf("restore managed DNS for previous deployment: %w", err)
			}
		}
	} else if verification != nil && (verification.dnsOwnershipChanged || verification.dnsApplyErr != nil) {
		if _, err := a.reconcileRecordedDNS(cleanupCtx); err != nil {
			dnsRollbackErr = fmt.Errorf("release candidate DNS ownership: %w", err)
		}
	}

	newRecord := prev.Record
	if newRecord.Version == 0 {
		newRecord.Version = state.Version
	}
	newRecord.Instance = instanceToState(reactivated)
	if err := a.saveState(newRecord); err != nil {
		rollbackErr = fmt.Errorf("persist reactivated previous instance: %w", err)
		stopErr := a.Process.Stop(cleanupCtx, reactivated)
		if stopErr != nil && !errors.Is(stopErr, mihomo.ErrProcessExited) {
			rollbackErr = fmt.Errorf("%w; stop reactivated previous: %w", rollbackErr, stopErr)
		}
		if dnsErr := a.safeRestoreDNSWithContext(cleanupCtx); dnsErr != nil {
			rollbackErr = fmt.Errorf("%w; safe DNS restoration: %w", rollbackErr, dnsErr)
		}
		return activationDoubleFailure(req, step, cause, rollbackErr)
	}
	if dnsRollbackErr != nil {
		return activationDoubleFailure(req, step, cause, dnsRollbackErr)
	}
	if err := a.clearPendingState(); err != nil {
		return fmt.Errorf("%s provider %s failed during %s: %w; recovery: rollback succeeded: reactivated previous provider %s (generation %s) and verified health, but clearing pending state failed: %w; recovery evidence retained; run 'mio recover'", req.Operation, req.Provider.Name, step, cause, prev.Provider, prev.Generation, err)
	}
	keep := []string{prev.Generation}
	if prev.Record.PreviousGeneration != "" && prev.Record.PreviousGeneration != prev.Generation {
		keep = append(keep, prev.Record.PreviousGeneration)
	}
	_ = state.PruneGenerations(a.Paths.StateDir, keep...)
	return activationFailure(req, step, cause, fmt.Sprintf("rollback succeeded: reactivated previous provider %s (generation %s) and verified health", prev.Provider, prev.Generation))
}

func (a *App) reconcileStartDNS(v verificationResult) ([]string, error) {
	if !v.dnsOwnershipChanged && v.dnsApplyErr != nil {
		return nil, nil
	}
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return a.reconcileRecordedDNS(cleanupCtx)
}

func (a *App) stopCandidate(inst mihomo.Instance) error {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := a.Process.Stop(cleanupCtx, inst)
	if err == nil || errors.Is(err, mihomo.ErrProcessExited) {
		return nil
	}
	return err
}

func finishStartEarlyFailure(primary error, warnings []string, dnsErr, stopErr error) error {
	primary = appendDNSWarnings(combineErrors(primary, stopErr), warnings)
	if dnsErr != nil {
		return fmt.Errorf("%w; DNS reconciliation failed: %v", primary, dnsErr)
	}
	return primary
}

func (a *App) safeRestoreDNS() error {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return a.safeRestoreDNSWithContext(cleanupCtx)
}

func (a *App) safeRestoreDNSWithContext(ctx context.Context) error {
	_, err := a.reconcileRecordedDNS(ctx)
	return err
}

func usesOperationFailureReport(req activationRequest) bool {
	return req.Operation == operationSwitch || req.Operation == operationRestart
}

func activationFailure(req activationRequest, step string, cause error, recovery string) error {
	return fmt.Errorf("%s provider %s failed during %s: %w; recovery: %s", req.Operation, req.Provider.Name, step, cause, recovery)
}

func activationDoubleFailure(req activationRequest, step string, cause, recoveryErr error) error {
	return fmt.Errorf("%s provider %s failed during %s: %w; recovery failed: rollback unsuccessful: %w; recovery evidence retained; run 'mio doctor' then 'mio recover'", req.Operation, req.Provider.Name, step, cause, recoveryErr)
}

func activationCleanupFailure(req activationRequest, outcome string, cause error) error {
	return fmt.Errorf("%s provider %s failed while clearing pending state after commit: %w; recovery: %s; run 'mio recover'", req.Operation, req.Provider.Name, cause, outcome)
}

func committedOutcome(req activationRequest, generation string) string {
	if req.CommitSelection {
		return fmt.Sprintf("selection %s and deployment generation %s remain committed", req.IntendedSelection, generation)
	}
	return fmt.Sprintf("deployment generation %s remains committed", generation)
}

func prepareRecovery(req activationRequest) string {
	if req.Previous.Running {
		return fmt.Sprintf("previous provider %s (generation %s) left running unchanged", displayProvider(req.Previous.Provider), req.Previous.Generation)
	}
	return stoppedRecovery(req)
}

func runningUnchangedRecovery(req activationRequest) string {
	return fmt.Sprintf("previous provider %s (generation %s) left running unchanged", displayProvider(req.Previous.Provider), req.Previous.Generation)
}

func stoppedRecovery(req activationRequest) string {
	if req.Previous.Selection != "" {
		return fmt.Sprintf("previous selection %s and deployment left unchanged", req.Previous.Selection)
	}
	return "previous selection and deployment left unchanged"
}

func stoppedFailureRecovery(req activationRequest) string {
	return "failed start left stopped; " + stoppedRecovery(req)
}
