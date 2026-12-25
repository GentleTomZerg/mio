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

// Stop signals only verified owned instances, restores managed DNS and clears
// interrupted evidence. It is the universal clean slate after an interruption.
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
	result := StopResult{AlreadyStopped: true}
	if record.Deployment != nil {
		result.Provider = record.Deployment.Provider
		result.Generation = record.Deployment.Generation
	}

	pending, pendingExists, pendingErr := state.LoadPending(a.Paths.StateDir)
	var problems []error
	pendingEvidenceUnresolved := pendingErr != nil
	if pendingErr != nil {
		problems = append(problems, fmt.Errorf("pending evidence is unreadable: %w", pendingErr))
		pending = state.Pending{}
		pendingExists = false
	}

	var pendingForInspect *state.Pending
	if pendingErr == nil && pendingExists {
		pendingForInspect = &pending
	}
	report, inspectErr := a.inspectOwnedProcesses(ctx, record, pendingForInspect)
	if inspectErr != nil {
		problems = append(problems, fmt.Errorf("inspect owned processes: %w", inspectErr))
		if pendingExists {
			pendingEvidenceUnresolved = true
		}
	}

	keepGenerations := make(map[string]bool)
	keepGeneration := func(generation string) {
		if generation != "" {
			keepGenerations[generation] = true
		}
	}
	if record.Deployment != nil {
		keepGeneration(record.Deployment.Generation)
	}
	keepGeneration(record.PreviousGeneration)

	var pendingInstance *mihomo.Instance
	if pendingExists && pending.Instance != nil {
		inst := instanceFromState(pending.Instance)
		pendingInstance = &inst
	}
	matchesPendingProcess := func(process ownedProcess) bool {
		if pendingInstance != nil && sameOwnedInstance(*pendingInstance, process.Instance) {
			return true
		}
		return pendingExists && pending.Candidate != "" && process.Generation == pending.Candidate
	}

	for _, process := range report.withStatus(processAmbiguous) {
		problems = append(problems, fmt.Errorf("%s process pid %d ownership is ambiguous: %w; foreign process left untouched", describeProcessSource(process), process.Instance.PID, process.Err))
		keepGeneration(process.Generation)
		if matchesPendingProcess(process) {
			pendingEvidenceUnresolved = true
		}
	}

	verified := report.verifiedInstances()
	needsElevation := false
	for _, process := range verified {
		if platform.NeedsElevation(process.Instance.UID) {
			needsElevation = true
			break
		}
	}
	var elevationErr error
	if needsElevation {
		elevationErr = a.Process.Authenticate(ctx)
		if elevationErr != nil {
			problems = append(problems, fmt.Errorf("authenticate elevation to stop owned processes: %w", elevationErr))
		}
	}
	pendingRecorded := false
	if len(verified) > 0 && elevationErr == nil && !pendingExists && pendingErr == nil {
		stopPending := state.Pending{
			Version:           state.Version,
			Operation:         "stop",
			Phase:             "stopping",
			Previous:          result.Generation,
			PreviousProvider:  result.Provider,
			PreviousSelection: record.SelectedProvider,
		}
		if len(verified) == 1 {
			stopPending.Instance = instanceToState(verified[0].Instance)
		}
		if err := a.savePending(stopPending); err != nil {
			problems = append(problems, fmt.Errorf("persist stop evidence: %w", err))
		} else {
			pendingRecorded = true
		}
	}

	stoppedAny := false
	stoppedInstances := make([]mihomo.Instance, 0, len(verified))
	for _, process := range verified {
		inst := process.Instance
		if platform.NeedsElevation(inst.UID) && elevationErr != nil {
			keepGeneration(process.Generation)
			if matchesPendingProcess(process) {
				pendingEvidenceUnresolved = true
			}
			continue
		}
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cleanupTimeout())
		stopErr := a.Process.Stop(stopCtx, inst)
		cancel()
		if stopErr != nil && !errors.Is(stopErr, mihomo.ErrProcessExited) {
			problems = append(problems, fmt.Errorf("stop owned process pid %d: %w", inst.PID, stopErr))
			keepGeneration(process.Generation)
			if matchesPendingProcess(process) {
				pendingEvidenceUnresolved = true
			}
			continue
		}
		stoppedInstances = append(stoppedInstances, inst)
		stoppedAny = true
	}

	stateChanged := false
	clearRecordedInstance := false
	if record.Instance != nil {
		recorded := instanceFromState(record.Instance)
		if process, found := findOwnedProcess(report, recorded); found {
			switch process.Status {
			case processExited:
				clearRecordedInstance = true
			case processVerified:
				for _, stopped := range stoppedInstances {
					if sameOwnedInstance(stopped, recorded) {
						clearRecordedInstance = true
					}
				}
			}
		}
	}
	if clearRecordedInstance {
		record.Instance = nil
		if err := a.saveState(record); err != nil {
			problems = append(problems, fmt.Errorf("clear recorded instance: %w", err))
		} else {
			stateChanged = true
		}
	}

	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cleanupTimeout())
	dnsWarnings, dnsErr := a.reconcileRecordedDNS(cleanupCtx)
	cancel()
	result.Warnings = append(result.Warnings, dnsWarnings...)
	if dnsErr != nil {
		problems = append(problems, fmt.Errorf("restore managed DNS: %w", dnsErr))
	}

	if pendingExists || pendingRecorded {
		if pendingEvidenceUnresolved {
			keepGeneration(pending.Candidate)
			keepGeneration(pending.Previous)
		} else if err := a.clearPendingState(); err != nil {
			problems = append(problems, fmt.Errorf("clear pending evidence: %w", err))
			keepGeneration(pending.Candidate)
		}
	}

	if pendingErr == nil && inspectErr == nil {
		keep := make([]string, 0, len(keepGenerations))
		for generation := range keepGenerations {
			keep = append(keep, generation)
		}
		if err := state.PruneGenerations(a.Paths.StateDir, keep...); err != nil {
			problems = append(problems, fmt.Errorf("prune generations: %w", err))
		}
	}
	if len(problems) > 0 {
		result.AlreadyStopped = !stoppedAny && !stateChanged
		return result, fmt.Errorf("stop incomplete: %w; unresolved evidence retained; run 'mio doctor' for details", joinErrors(problems))
	}
	result.AlreadyStopped = !stoppedAny
	return result, nil
}

func (a *App) cleanupTimeout() time.Duration {
	timeout := 10 * time.Second
	if startup := a.Preferences.Health.StartupTimeout; startup > 0 {
		timeout = startup + 10*time.Second
	}
	return timeout
}

func findOwnedProcess(report ownedProcessReport, inst mihomo.Instance) (ownedProcess, bool) {
	for _, process := range report.Processes {
		if sameOwnedInstance(process.Instance, inst) {
			return process, true
		}
	}
	return ownedProcess{}, false
}

func describeProcessSource(process ownedProcess) string {
	if process.Generation != "" {
		return fmt.Sprintf("%s process for generation %s", process.Source, process.Generation)
	}
	return process.Source
}
