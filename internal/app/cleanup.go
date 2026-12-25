package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/state"
)

// ProcessLocator is an optional process adapter capability. Doctor and stop
// use it to discover live owned processes by each known generation runtime
// path, including a candidate launched just before a crash.
type ProcessLocator interface {
	Locate(ctx context.Context, runtimePath string) ([]mihomo.Instance, error)
}

// ProcessBatchLocator is the efficient variant of ProcessLocator used by the
// concrete mihomo process adapter to discover several generation runtime paths
// with one process-table scan.
type ProcessBatchLocator interface {
	LocateAll(ctx context.Context, runtimePaths []string) (map[string][]mihomo.Instance, error)
}

type processStatus int

const (
	processVerified processStatus = iota
	processExited
	processAmbiguous
)

type ownedProcess struct {
	Instance   mihomo.Instance
	Generation string
	Source     string
	Status     processStatus
	Err        error
}

type ownedProcessReport struct {
	Processes []ownedProcess
}

func (r ownedProcessReport) withStatus(status processStatus) []ownedProcess {
	found := make([]ownedProcess, 0)
	for _, process := range r.Processes {
		if process.Status == status {
			found = append(found, process)
		}
	}
	return found
}

func sameOwnedInstance(a, b mihomo.Instance) bool {
	if a.PID != b.PID || a.UID != b.UID {
		return false
	}
	if a.StartToken != "" && b.StartToken != "" {
		return a.StartToken == b.StartToken
	}
	if !a.StartedAt.IsZero() && !b.StartedAt.IsZero() {
		return a.StartedAt.Equal(b.StartedAt)
	}
	return true
}

// inspectOwnedProcesses classifies every live owned process known from recorded
// state, pending evidence, and known generation runtime paths. It never signals
// processes; ambiguous or foreign identities are reported untouched.
func (a *App) inspectOwnedProcesses(ctx context.Context, record state.Record, pending *state.Pending) (ownedProcessReport, error) {
	report := ownedProcessReport{}
	if ctx == nil {
		ctx = context.Background()
	}

	add := func(inst mihomo.Instance, generation, source string) {
		for _, existing := range report.Processes {
			if sameOwnedInstance(existing.Instance, inst) {
				return
			}
		}
		process := ownedProcess{
			Instance:   inst,
			Generation: generation,
			Source:     source,
		}
		if _, err := a.Process.Check(inst); err != nil {
			if errors.Is(err, mihomo.ErrProcessExited) {
				process.Status = processExited
			} else {
				process.Status = processAmbiguous
				process.Err = err
			}
		} else {
			process.Status = processVerified
		}
		report.Processes = append(report.Processes, process)
	}

	if record.Instance != nil {
		generation := ""
		if record.Deployment != nil {
			generation = record.Deployment.Generation
		}
		add(instanceFromState(record.Instance), generation, "recorded")
	}
	if pending != nil && pending.Instance != nil {
		generation := pending.Candidate
		if generation == "" {
			generation = pending.Previous
		}
		add(instanceFromState(pending.Instance), generation, "pending")
	}

	generations, err := state.ListGenerations(a.Paths.StateDir)
	if err != nil {
		return report, err
	}
	if len(generations) == 0 {
		return report, nil
	}
	if batch, ok := a.Process.(ProcessBatchLocator); ok {
		runtimePaths := make([]string, 0, len(generations))
		pathsByGeneration := make(map[string]string, len(generations))
		for _, generation := range generations {
			runtimePath, err := state.RuntimePath(a.Paths.StateDir, generation)
			if err != nil {
				return report, err
			}
			runtimePaths = append(runtimePaths, runtimePath)
			pathsByGeneration[generation] = filepath.Clean(runtimePath)
		}
		located, err := batch.LocateAll(ctx, runtimePaths)
		if err != nil {
			return report, fmt.Errorf("locate owned processes: %w", err)
		}
		for _, generation := range generations {
			for _, inst := range located[pathsByGeneration[generation]] {
				add(inst, generation, "generation "+generation)
			}
		}
		return report, nil
	}
	locator, ok := a.Process.(ProcessLocator)
	if !ok {
		return report, nil
	}
	for _, generation := range generations {
		runtimePath, err := state.RuntimePath(a.Paths.StateDir, generation)
		if err != nil {
			return report, err
		}
		matches, err := locator.Locate(ctx, runtimePath)
		if err != nil {
			return report, fmt.Errorf("locate owned process for generation %s: %w", generation, err)
		}
		for _, inst := range matches {
			add(inst, generation, "generation "+generation)
		}
	}
	return report, nil
}

func (r ownedProcessReport) unaccountedVerified(record state.Record) []ownedProcess {
	var recorded *mihomo.Instance
	if record.Instance != nil {
		inst := instanceFromState(record.Instance)
		recorded = &inst
	}
	unaccounted := make([]ownedProcess, 0)
	for _, process := range r.Processes {
		if process.Status != processVerified {
			continue
		}
		if recorded != nil && sameOwnedInstance(process.Instance, *recorded) {
			continue
		}
		unaccounted = append(unaccounted, process)
	}
	return unaccounted
}

func (r ownedProcessReport) verifiedInstances() []ownedProcess {
	return r.withStatus(processVerified)
}

type joinedErrors struct {
	errs []error
}

func (e *joinedErrors) Error() string {
	messages := make([]string, 0, len(e.errs))
	for _, err := range e.errs {
		messages = append(messages, err.Error())
	}
	return strings.Join(messages, "; ")
}

func (e *joinedErrors) Unwrap() []error { return e.errs }

// joinErrors preserves every wrapped error while presenting one semicolon-
// separated diagnostic, matching mio's terminal error style.
func joinErrors(errs []error) error {
	problems := make([]error, 0, len(errs))
	for _, err := range errs {
		if err != nil {
			problems = append(problems, err)
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return &joinedErrors{errs: problems}
}

// ensureCleanBaseline refuses mutations while interrupted evidence or an
// unaccounted live owned process exists. Only stop is allowed to clean it.
func (a *App) ensureCleanBaseline(ctx context.Context) error {
	pending, exists, err := state.LoadPending(a.Paths.StateDir)
	if err != nil {
		return fmt.Errorf("interrupted evidence is unreadable: %w; run 'mio doctor' for details", err)
	}
	if exists {
		detail := "interrupted operation evidence is recorded"
		if pending.Operation != "" {
			detail = fmt.Sprintf("interrupted %s operation is recorded", pending.Operation)
			if pending.Phase != "" {
				detail += fmt.Sprintf(" (phase %s)", pending.Phase)
			}
		}
		return fmt.Errorf("%s; run 'mio doctor' for details, then 'mio stop' to clean up before retrying", detail)
	}
	record, err := state.Load(a.Paths.StateDir)
	if err != nil {
		return fmt.Errorf("committed state is unreadable: %w; run 'mio doctor' for details", err)
	}
	report, err := a.inspectOwnedProcesses(ctx, record, nil)
	if err != nil {
		return fmt.Errorf("inspect owned processes: %w; run 'mio doctor' for details", err)
	}
	for _, process := range report.withStatus(processAmbiguous) {
		return fmt.Errorf("process conflict: %s pid %d ownership is ambiguous: %v; refusing to adopt or signal foreign process; run 'mio doctor' for details", describeProcessSource(process), process.Instance.PID, process.Err)
	}
	unaccounted := report.unaccountedVerified(record)
	if len(unaccounted) > 0 {
		process := unaccounted[0]
		generation := ""
		if process.Generation != "" {
			generation = fmt.Sprintf(" (generation %s)", process.Generation)
		}
		return fmt.Errorf("process conflict: live owned process pid %d%s is not the recorded committed instance; run 'mio doctor' for details, then 'mio stop' to clean up", process.Instance.PID, generation)
	}
	return nil
}
