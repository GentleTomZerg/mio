---
name: verify-mio-lifecycle
description: Formally verify mio's running provider-switch activation and recovery protocol for crash-safe selection and owned-process accounting with a TLA+ model checked by TLC. Use when changing internal/app/activation.go, recover.go, mutation.go, switch.go, restart.go, start.go, stop.go, internal/state/state.go, internal/state/files.go, or internal/mihomo/process.go launch/locate/stop behavior, or when reviewing whether a crash between durable writes can lose a process or promote an uncommitted provider.
---

# Verify mio lifecycle crash safety

The TLA+ model in `spec/MioLifecycle.tla` checks what happens when `mio` is
killed between any two steps of a running `provider switch` or of `mio recover`.
It answers two ordering questions that ordinary tests only sample.

## Properties and harm

- `PendingSelectionSafe`: while a switch is pending, `state.json` selection may
  remain the previous selection or may equal the intended selection only in the
  same atomic write that records the candidate deployment and its instance.
  Harm: a crash cannot silently promote a pending provider into the next-start
  selection.
- `ProcessAccounting`: after a command stops or crashes, every live owned mihomo
  process can be identified from `state.json` or `pending.json` evidence (the
  saved instance, the pending candidate instance, or the candidate runtime path
  searched by `ProcessLocator.Locate`); with no pending record, a saved instance
  is live exactly when one is live. Harm: a crash between launching a process
  and recording its identity leaves an orphan that `mio recover` cannot find,
  stop, or avoid duplicating on the next recovery.

`PendingSelectionSafe` passes. `ProcessAccounting` currently **fails** on the
known finding below; both outcomes are the expected baseline at the sync commit.

## Run

From the repository root:

```sh
.agents/skills/verify-mio-lifecycle/scripts/check
```

Optional targeted runs:

```sh
.agents/skills/verify-mio-lifecycle/scripts/check selection
.agents/skills/verify-mio-lifecycle/scripts/check process
.agents/skills/verify-mio-lifecycle/scripts/check self-test
```

`check` runs TLC 2.19 from `tla2tools-1.7.4.jar` (SHA-256
`936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88`) with
`-workers 1 -fp 0 -lncheck final -seed 1`. The first run downloads the pinned
jar to `${MIO_TLA_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/mio-tla}` after
checking its checksum. Java 11 or later must be on `PATH`. A run takes about a
second. Exit `0` means every requested property passed; `1` means an invariant
failed (expected while the finding exists); `2` means a tool, model, or checksum
error.

Read every TLA+ result with the pstack `/statechart` skill. It turns an
invariant violation into its shortest path in plain words and draws the state
graph. Do not diagnose a failure from the raw TLC state dump alone.

## Current finding (baseline: `ProcessAccounting` fails)

Counterexample in code terms, found at depth 12 of the model:

1. A running `switch` from `work` to `travel` writes `pending.json` with phase
   `replacing` and stops the old `work` process (`activation.go:263-273`), then
   `mio` crashes before writing phase `launching`.
2. `mio recover` sees no candidate process, finds the recorded old instance
   exited, and calls `recoverReplacementPrevious` (`recover.go:338`), which
   launches the previous `work` generation through `launchRuntime`
   (`recover.go:376`).
3. `mio` crashes before `saveState(newRecord)` at `recover.go:397`. The new
   `work` process is live, but `state.json` still records the old exited PID
   and `pending.json` identifies only candidate generation `travel`.
4. The next `mio recover` does not locate the live previous generation:
   `pendingCandidateInstances` only calls `Locate` for the candidate runtime
   path (`recover.go:240-258`). It launches another previous process, leaving
   the first one unrecorded.

This was replayed against the real Go code with the `internal/app` fixture and
a crash injected at `persistState` after `RecLaunchPrevious`: two live stub
mihomo processes remained after the second recovery, only the newer one in
`state.json`. On a real host, the duplicate launch may instead fail on port
binding; either way the earlier live process remains unrecorded and is not
stopped by recovery. Do not weaken `ProcessAccounting` or hide the crash window
to make the check pass. Fix the code (for example by persisting the launched
previous identity before it can be lost, or by locating/stopping it during
recovery), then update this section and the sync commit.

## Telling a real bug from a modeling error

Every model action maps to a code step in the coverage table below. To read a
failure:

1. Use `/statechart` to get the shortest path and each action name.
2. Match each action to the listed code lines. Confirm the crash point is a
   real gap between two statements, not a state where the code keeps the
   identity in memory and writes it before any external effect.
3. Check the assumptions in "Scope and bounds". A path that relies on something
   the real code prevents (for example a second concurrent command, which the OS
   lock excludes) is a model bug: fix the model, not the property.
4. Before reporting a new finding, replay the path with a real Go test or the
   `verify-mio` harness where the environment permits. If the code does not
   behave that way, keep investigating the model until the mismatch is explained.
5. Never weaken an invariant, drop a crash action, or alter the model only to
   turn a finding green. If it is a finding, leave it red and report it.

## Coverage and sync point

Covered code and the model actions that mirror it:

| Code (path:function/line) | Model actions |
| --- | --- |
| `internal/app/switch.go:33` `SwitchDetailed`, `internal/app/mutation.go:27` `prepareMutationTarget`, `internal/app/activation.go:171` `activate`, `:203-263` pending prepared/replacing | `SwitchStart`, `SwitchPrepare`, `SwitchSavePrepared`, `SwitchSaveReplacing` |
| `internal/app/activation.go:272-273` `Process.Stop` previous | `StopPrevious` |
| `internal/app/activation.go:306-320` pending launching + `Process.Launch` candidate | `SwitchSaveLaunching`, `SwitchLaunchCandidate` |
| `internal/app/activation.go:335-404` pending activating/identity, verify, pending committing | `SwitchSaveActivating`, `SwitchVerify`, `SwitchSaveCommitting`, `SwitchSaveCommitState` |
| `internal/app/activation.go:432-462` committed record write and clear pending | `SwitchSaveCommitState`, `SwitchClearPending` |
| `internal/app/recover.go:65` `recoverPending`, `:121` `pendingCommitted`, `:152` `finishCommittedRecovery`, `:178` `recoverActivationPending` | `RecoverStart`, `RecStartNothing`, `RecCommitted`, `RecClearCommitted` |
| `internal/app/recover.go:240-258` `pendingCandidateInstances` (`Locate` by candidate runtime path only) | `RecUseStoredCandidate`, `RecLocateOne`, `RecPersistLocated`, `RecLocateNone`, `RecLocateAmbiguous`, `RecNoLocate` |
| `internal/app/recover.go:178-240` candidate inspect/stop, `:301` `finishNoLiveChangesRecovery`, `:323` `recoverPreviousBeforeReplacement` | `RecCandidateRunning`, `RecCandidateExited`, `RecNoCandidatePreviousRunning`, `RecNoCandidatePreviousNotRunning`, `RecClearNoChanges` |
| `internal/app/recover.go:338-412` `recoverReplacementPrevious` (previous live check, `launchRuntime` at `:376`, verify at `:380`, `saveState` at `:397`, clear pending at `:409`) | `RecPreviousRunning`, `RecLaunchPrevious`, `RecVerifyPrevious`, `RecSavePrevious`, `RecClearRollback` |
| `internal/state/state.go:77` `Save`, `:115` `SavePending`, `:133` `ClearPending`, `internal/state/files.go:242` `writeAtomic` | every `*Save*`, `*Persist*`, `*Clear*` action; atomic file replace is one model step |
| `internal/mihomo/process.go:112` `Launch`, `:269` `Locate`, `:332` `Stop` | `StopPrevious`, `SwitchLaunchCandidate`, `RecLaunchPrevious`, `Accounted(p)` candidate-path lookup, `Crash` leaves live processes intact |

Sync commit: `da4d994131f08ae57163242fdce97c0e1a58feb8`.

Before trusting this verification on another commit, run:

```sh
git diff da4d994131f08ae57163242fdce97c0e1a58feb8..HEAD -- \
  internal/app/activation.go internal/app/recover.go internal/app/mutation.go \
  internal/app/switch.go internal/app/restart.go internal/app/start.go \
  internal/app/stop.go internal/state/state.go internal/state/files.go \
  internal/mihomo/process.go
```

If any covered function changed, compare the change with its model actions
above. Update the model when code behavior intentionally changed (new phase,
new durable write, different ordering, or a fixed finding), rerun `check`, and
rerun `check self-test` to confirm each property still fails on its mutant.
Only after confirming the model describes the code at the new commit, move the
sync commit forward with:

```sh
git rev-parse HEAD
```

If a change was made without rerunning this check, use the pstack
`/maintain-formal-verification-skill` skill to bring the verification back in
line.

## Able to fail (mutation self-test)

`check self-test` proves each invariant is enforced, not merely written:

- `selection` mutant changes `SwitchSaveCommitting` to write the intended
  selection one step before the deployment commit; TLC catches
  `PendingSelectionSafe` at TLC exit 12.
- `process` mutant removes the `rec.instance` save in `RecSavePrevious` so
  recovery clears pending without recording the relaunched previous process;
  TLC catches `ProcessAccounting` at TLC exit 12.

If a mutant is reported `MISSED`, the model or invariant was weakened. If the
pattern is not found, the model text changed and the mutant needs updating.

## Scope and bounds

Bounds in `spec/selection.cfg` and `spec/process.cfg`: `MaxGen = 3`,
`MaxPid = 6`, one initial running `work` deployment on generation 0, two
providers named `work` and `travel`.

Modelled: the all-success path of a running provider switch; crash at every
action boundary including during recovery; one live process token per launch;
`state.json` and `pending.json` writes/clears; recovery's committed check,
candidate lookup by stored instance or `Locate(candidate runtime)`, previous
recovery, relaunch and persist; stale saved instance; idempotent recovery with
no pending work.

Not modelled: DNS ownership and `dns.json`; `stop`; stopped switch; `start`;
`restart`; `recoverRunningReplacement` on activation failure; verification,
stop, launch, or inspection failures; port conflicts; generation directory
allocation/pruning and file permissions; external process exit or PID reuse;
concurrent commands (excluded by the OS lock); real controller/proxy health;
automatic reconciliation at the start of a later mutation (the model calls
`Recover` explicitly, which uses the same `recoverPending` path). A pass covers
the bounded model only, not the whole system.
