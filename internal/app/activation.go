package app

import (
	"context"
	"errors"
	"fmt"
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

type activationCleanup struct {
	warnings []string
	err      error
}

func failedActivationError(req activationRequest, step string, cause error, outcome string, cleanup activationCleanup) error {
	var err error
	if usesOperationFailureReport(req) {
		err = fmt.Errorf("%s provider %s failed during %s: %w; %s", req.Operation, req.Provider.Name, step, cause, outcome)
	} else {
		err = fmt.Errorf("%w; %s", cause, outcome)
	}
	if len(cleanup.warnings) > 0 {
		err = fmt.Errorf("%w; %s", err, strings.Join(cleanup.warnings, "; "))
	}
	if cleanup.err != nil {
		err = fmt.Errorf("%w; cleanup incomplete: %v; interrupted evidence retained; run 'mio doctor' then 'mio stop'", err, cleanup.err)
	}
	return err
}

// cleanupFailedActivation cleans only the artifacts this invocation touched:
// the candidate it launched and DNS ownership it changed. It never relaunches
// the previous deployment.
func (a *App) cleanupFailedActivation(ctx context.Context, req activationRequest, candGeneration string, launched *mihomo.Instance, previousStopped bool) activationCleanup {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cleanupTimeout())
	defer cancel()
	var cleanup activationCleanup
	var problems []string

	if launched != nil {
		if err := a.Process.Stop(cleanupCtx, *launched); err != nil && !errors.Is(err, mihomo.ErrProcessExited) {
			problems = append(problems, fmt.Sprintf("stop candidate provider %s (generation %s): %v", req.Provider.Name, candGeneration, err))
		}
	}

	dnsWarnings, dnsErr := a.reconcileRecordedDNS(cleanupCtx)
	cleanup.warnings = append(cleanup.warnings, dnsWarnings...)
	if dnsErr != nil {
		problems = append(problems, fmt.Sprintf("restore managed DNS: %v", dnsErr))
	}

	if previousStopped {
		record, err := state.Load(a.Paths.StateDir)
		if err != nil {
			problems = append(problems, fmt.Sprintf("read state after stopped previous: %v", err))
		} else if record.Instance != nil {
			record.Instance = nil
			if err := a.saveState(record); err != nil {
				problems = append(problems, fmt.Sprintf("clear stale recorded instance: %v", err))
			}
		}
	}

	if len(problems) == 0 {
		if err := a.clearPendingState(); err != nil {
			problems = append(problems, fmt.Sprintf("clear interrupted evidence: %v", err))
		}
	}
	if len(problems) > 0 {
		cleanup.err = fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return cleanup
}

func (a *App) bestEffortDNSRestore(ctx context.Context) ([]string, error) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cleanupTimeout())
	defer cancel()
	return a.reconcileRecordedDNS(cleanupCtx)
}

// activate is the single activation core used by start, restart and switch. It prepares
// a candidate, persists evidence, optionally replaces the owned process,
// verifies health and atomically commits deployment (and intended selection
// when asked). Failures clean only effects of this invocation and never
// relaunch the previous deployment.
func (a *App) activate(ctx context.Context, req activationRequest) (activationResult, error) {
	if req.Replace {
		if _, _, err := state.LoadDNS(a.Paths.StateDir); err != nil {
			cause := fmt.Errorf("prepare provider %s: inspect DNS ownership: %w", req.Provider.Name, err)
			return activationResult{}, failedActivationError(req, "preparation", cause, previousUnchangedOutcome(req), activationCleanup{})
		}
	}

	cand, err := a.prepareCandidate(ctx, req.Provider)
	if err != nil {
		cause := fmt.Errorf("prepare provider %s: %w", req.Provider.Name, err)
		if usesOperationFailureReport(req) {
			return activationResult{}, failedActivationError(req, "preparation", cause, previousUnchangedOutcome(req), activationCleanup{})
		}
		return activationResult{}, cause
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
			return activationResult{}, failedActivationError(req, "authentication", cause, previousUnchangedOutcome(req), activationCleanup{})
		}
		return activationResult{}, cause
	}

	pending := state.Pending{
		Version:           state.Version,
		Operation:         req.Operation,
		Phase:             "prepared",
		Previous:          req.Previous.Generation,
		PreviousProvider:  req.Previous.Provider,
		PreviousSelection: req.Previous.Selection,
		Candidate:         cand.generation,
		CandidateProvider: req.Provider.Name,
		IntendedSelection: req.IntendedSelection,
	}
	if err := a.savePending(pending); err != nil {
		cause := fmt.Errorf("prepare provider %s: persist interrupted evidence: %w", req.Provider.Name, err)
		if usesOperationFailureReport(req) {
			return activationResult{}, failedActivationError(req, "preparation", cause, previousUnchangedOutcome(req), activationCleanup{})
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
			cause := fmt.Errorf("persist interrupted commit evidence: %w", err)
			if usesOperationFailureReport(req) {
				return activationResult{}, failedActivationError(req, "commit", cause, previousUnchangedOutcome(req), activationCleanup{})
			}
			return activationResult{}, cause
		}
		newRecord := buildCommittedRecord(req, cand.generation, nil)
		if err := a.saveState(newRecord); err != nil {
			clearPending()
			cause := fmt.Errorf("commit deployment and selection: %w", err)
			if usesOperationFailureReport(req) {
				return activationResult{}, failedActivationError(req, "commit", cause, previousUnchangedOutcome(req), activationCleanup{})
			}
			return activationResult{}, cause
		}
		cleanupCandidate = false
		if err := a.clearPendingState(); err != nil {
			return activationResult{}, activationCleanupFailure(req, cand.generation, err)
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
			cause := fmt.Errorf("persist replace evidence: %w", err)
			return activationResult{}, failedActivationError(req, "activation", cause, previousUnchangedOutcome(req), activationCleanup{})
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
				outcome := fmt.Sprintf("previous provider %s (generation %s) is still running unchanged", displayProvider(req.Previous.Provider), req.Previous.Generation)
				return activationResult{}, failedActivationError(req, "activation", stopCause, outcome, activationCleanup{})
			case errors.Is(checkErr, mihomo.ErrProcessExited):
				cleanup := a.cleanupFailedActivation(ctx, req, cand.generation, nil, true)
				if cleanup.err != nil {
					cleanupCandidate = false
				}
				return activationResult{}, failedActivationError(req, "activation", stopCause, stoppedAfterReplacementOutcome(req), cleanup)
			default:
				cleanupCandidate = false
				warnings, dnsErr := a.bestEffortDNSRestore(ctx)
				outcome := fmt.Sprintf("previous process ownership is ambiguous: %v; run 'mio doctor' for details", checkErr)
				cleanup := activationCleanup{warnings: warnings}
				if dnsErr != nil {
					cleanup.err = fmt.Errorf("restore managed DNS: %w", dnsErr)
				}
				return activationResult{}, failedActivationError(req, "activation", stopCause, outcome, cleanup)
			}
		}
	}

	pending.Phase = "launching"
	if err := a.savePending(pending); err != nil {
		cause := fmt.Errorf("persist launch evidence: %w", err)
		if req.Replace {
			cleanup := a.cleanupFailedActivation(ctx, req, cand.generation, nil, true)
			if cleanup.err != nil {
				cleanupCandidate = false
			}
			return activationResult{}, failedActivationError(req, "activation", cause, stoppedAfterReplacementOutcome(req), cleanup)
		}
		clearPending()
		if usesOperationFailureReport(req) {
			return activationResult{}, failedActivationError(req, "activation", cause, previousUnchangedOutcome(req), activationCleanup{})
		}
		return activationResult{}, cause
	}

	inst, err := a.Process.Launch(ctx, cand.runtimePath, mihomo.LaunchOptions{Elevated: cand.requirements.TUN})
	if err != nil {
		cause := fmt.Errorf("launch provider %s: %w", req.Provider.Name, err)
		if req.Replace {
			cleanup := a.cleanupFailedActivation(ctx, req, cand.generation, nil, true)
			if cleanup.err != nil {
				cleanupCandidate = false
			}
			return activationResult{}, failedActivationError(req, "activation", cause, stoppedAfterReplacementOutcome(req), cleanup)
		}
		clearPending()
		if usesOperationFailureReport(req) {
			return activationResult{}, failedActivationError(req, "activation", cause, failedStartOutcome(), activationCleanup{})
		}
		return activationResult{}, cause
	}

	pending.Phase = "activating"
	pending.Instance = instanceToState(inst)
	if err := a.savePending(pending); err != nil {
		cause := fmt.Errorf("persist candidate identity: %w", err)
		cleanup := a.cleanupFailedActivation(ctx, req, cand.generation, &inst, req.Replace)
		if cleanup.err != nil {
			cleanupCandidate = false
		}
		outcome := failedStartOutcome()
		if req.Replace {
			outcome = stoppedAfterReplacementOutcome(req)
		}
		return activationResult{}, failedActivationError(req, "activation", cause, outcome, cleanup)
	}

	verification := a.verifyCandidate(ctx, cand, inst)
	if verification.failure != nil {
		cleanup := a.cleanupFailedActivation(ctx, req, cand.generation, &inst, req.Replace)
		if cleanup.err != nil {
			cleanupCandidate = false
		}
		outcome := failedStartOutcome()
		if req.Replace {
			outcome = stoppedAfterReplacementOutcome(req)
		}
		return activationResult{}, failedActivationError(req, "activation", verification.failure, outcome, cleanup)
	}

	pending.Phase = "committing"
	if err := a.savePending(pending); err != nil {
		cause := fmt.Errorf("persist commit evidence: %w", err)
		cleanup := a.cleanupFailedActivation(ctx, req, cand.generation, &inst, req.Replace)
		if cleanup.err != nil {
			cleanupCandidate = false
		}
		outcome := failedStartOutcome()
		if req.Replace {
			outcome = stoppedAfterReplacementOutcome(req)
		}
		return activationResult{}, failedActivationError(req, "commit", cause, outcome, cleanup)
	}

	newRecord := buildCommittedRecord(req, cand.generation, &inst)
	if err := a.saveState(newRecord); err != nil {
		cause := fmt.Errorf("commit deployment state: %w", err)
		cleanup := a.cleanupFailedActivation(ctx, req, cand.generation, &inst, req.Replace)
		if cleanup.err != nil {
			cleanupCandidate = false
		}
		outcome := failedStartOutcome()
		if req.Replace {
			outcome = stoppedAfterReplacementOutcome(req)
		}
		return activationResult{}, failedActivationError(req, "commit", cause, outcome, cleanup)
	}
	cleanupCandidate = false
	if err := a.clearPendingState(); err != nil {
		return activationResult{}, activationCleanupFailure(req, cand.generation, err)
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

func usesOperationFailureReport(req activationRequest) bool {
	return req.Operation == operationSwitch || req.Operation == operationRestart
}

func previousUnchangedOutcome(req activationRequest) string {
	if req.Previous.Running {
		return fmt.Sprintf("previous provider %s (generation %s) left running unchanged", displayProvider(req.Previous.Provider), req.Previous.Generation)
	}
	if req.Previous.Selection != "" {
		return fmt.Sprintf("previous selection %s and deployment left unchanged", req.Previous.Selection)
	}
	return "previous selection and deployment left unchanged"
}

func stoppedAfterReplacementOutcome(req activationRequest) string {
	return fmt.Sprintf("previous provider %s (generation %s) is stopped; run 'mio start' to restore service", displayProvider(req.Previous.Provider), req.Previous.Generation)
}

func failedStartOutcome() string {
	return "candidate stopped and managed DNS restored; no deployment is running; run 'mio start' to retry"
}

func activationCleanupFailure(req activationRequest, generation string, cause error) error {
	return fmt.Errorf("%s provider %s committed generation %s but failed to clear interrupted evidence: %w; deployment remains committed; run 'mio doctor' then 'mio stop' before starting again", req.Operation, req.Provider.Name, generation, cause)
}
