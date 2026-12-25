package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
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
	var unresolved []string
	if pendingErr != nil {
		unresolved = append(unresolved, fmt.Sprintf("pending evidence is unreadable: %v", pendingErr))
		pending = state.Pending{}
		pendingExists = false
	}

	var pendingForInspect *state.Pending
	if pendingErr == nil && pendingExists {
		pendingForInspect = &pending
	}
	report, inspectErr := a.inspectOwnedProcesses(ctx, record, pendingForInspect)
	if inspectErr != nil {
		unresolved = append(unresolved, fmt.Sprintf("inspect owned processes: %v", inspectErr))
	}
	for _, process := range report.withStatus(processAmbiguous) {
		unresolved = append(unresolved, fmt.Sprintf("%s process pid %d ownership is ambiguous: %v; foreign process left untouched", describeProcessSource(process), process.Instance.PID, process.Err))
	}

	verified := report.verifiedInstances()
	needsElevation := false
	for _, process := range verified {
		if platform.NeedsElevation(process.Instance.UID) {
			needsElevation = true
			break
		}
	}
	elevationErr := error(nil)
	if needsElevation {
		elevationErr = a.Process.Authenticate(ctx)
		if elevationErr != nil {
			unresolved = append(unresolved, fmt.Sprintf("authenticate elevation to stop owned processes: %v", elevationErr))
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
			unresolved = append(unresolved, fmt.Sprintf("persist stop evidence: %v", err))
		} else {
			pendingRecorded = true
		}
	}

	stoppedAny := false
	stoppedInstances := make([]mihomo.Instance, 0, len(verified))
	for _, process := range verified {
		inst := process.Instance
		if platform.NeedsElevation(inst.UID) && elevationErr != nil {
			continue
		}
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cleanupTimeout())
		stopErr := a.Process.Stop(stopCtx, inst)
		cancel()
		if stopErr != nil && !errors.Is(stopErr, mihomo.ErrProcessExited) {
			unresolved = append(unresolved, fmt.Sprintf("stop owned process pid %d: %v", inst.PID, stopErr))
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
			case processExitedFound:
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
			unresolved = append(unresolved, fmt.Sprintf("clear recorded instance: %v", err))
		} else {
			stateChanged = true
		}
	}

	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cleanupTimeout())
	dnsWarnings, dnsErr := a.reconcileRecordedDNS(cleanupCtx)
	cancel()
	result.Warnings = append(result.Warnings, dnsWarnings...)
	if dnsErr != nil {
		unresolved = append(unresolved, fmt.Sprintf("restore managed DNS: %v", dnsErr))
	}

	if len(unresolved) == 0 {
		if pendingExists || pendingRecorded {
			if err := a.clearPendingState(); err != nil {
				unresolved = append(unresolved, fmt.Sprintf("clear pending evidence: %v", err))
			}
		}
		keep := make([]string, 0, 2)
		if record.Deployment != nil && record.Deployment.Generation != "" {
			keep = append(keep, record.Deployment.Generation)
		}
		if record.PreviousGeneration != "" {
			keep = append(keep, record.PreviousGeneration)
		}
		if err := state.PruneGenerations(a.Paths.StateDir, keep...); err != nil {
			unresolved = append(unresolved, fmt.Sprintf("prune generations: %v", err))
		}
	}
	if len(unresolved) > 0 {
		result.AlreadyStopped = !stoppedAny && !stateChanged
		return result, fmt.Errorf("stop incomplete: %s; unresolved evidence retained; run 'mio doctor' for details", strings.Join(unresolved, "; "))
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
