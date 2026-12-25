---
name: verify-mio-lifecycle
description: Formally verify mio's running provider-switch activation, live failure cleanup and doctor/stop interrupted-state cleanup protocol for crash-safe selection and owned-process discoverability with a TLA+ model checked by TLC. Use when changing internal/app/activation.go, cleanup.go, doctor.go, mutation.go, switch.go, restart.go, start.go, stop.go, status.go, internal/state/state.go, internal/state/files.go, internal/platform/process_args_*.go, or internal/mihomo/process.go launch/locate/stop behavior, or when reviewing whether a crash between durable writes can leave an undiscoverable process or promote an uncommitted provider.
---

# Verify mio lifecycle crash safety

The TLA+ model in `spec/MioLifecycle.tla` checks what happens when `mio` is
killed between any two steps of a running `provider switch`, of live failure
cleanup, or of the `stop` clean-slate protocol. It answers two ordering
questions that ordinary tests only sample.

## Properties and harm

- `PendingSelectionSafe`: while a switch is pending, `state.json` selection may
  remain the previous selection or may equal the intended selection only in the
  same atomic write that records the candidate deployment and its instance.
  Harm: a crash cannot silently promote a pending provider into the next-start
  selection.
- `ProcessDiscoverability`: after a command stops, fails cleanup or crashes,
  every live owned mihomo process is discoverable from `state.json`, pending
  evidence, or a known generation runtime path; with no pending evidence, a
  recorded instance is live exactly when one is live. `doctor` reports this
  evidence read-only and `stop` removes every discoverable process. Harm: a
  launch that is not traceable to durable evidence or a generation runtime path
  leaves an orphan that `doctor` cannot report and `stop` cannot clean, and a
  later start can duplicate it.

Both properties pass at the sync commit.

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
failed; `2` means a tool, model, or checksum error.

Read every TLA+ result with the pstack `/statechart` skill. It turns an
invariant violation into its shortest path in plain words and draws the state
graph. Do not diagnose a failure from the raw TLC state dump alone.

## Telling a real bug from a modeling error

Every model action maps to a code step in the coverage table below. To read a
failure:

1. Use `/statechart` to get the shortest path and each action name.
2. Match each action to the listed code lines. Confirm the crash point is a
   real gap between two statements, not a state where the code keeps the
   identity in memory and writes it before any external effect.
3. Check the assumptions in "Scope and bounds". A path that relies on something
   the real code prevents (for example a second concurrent command, which the OS
   lock excludes, or ambiguous identities, which stop refuses to signal) is a
   model bug: fix the model, not the property.
4. Before reporting a new finding, replay the path with a real Go test or the
   `verify-mio` harness where the environment permits. If the code does not
   behave that way, keep investigating the model until the mismatch is explained.
5. Never weaken an invariant, drop a crash action, or alter the model only to
   turn a finding green. If it is a finding, leave it red and report it.

## Coverage and sync point

Covered code and the model actions that mirror it:

| Code (path:function/line) | Model actions |
| --- | --- |
| `internal/app/switch.go:33` `SwitchDetailed`, `internal/app/mutation.go:27` `prepareMutationTarget`, `internal/app/cleanup.go:206` `ensureCleanBaseline`, `internal/app/activation.go:243` `activate`, pending prepared/replacing | `SwitchStart`, `SwitchPrepare`, `SwitchSavePrepared`, `SwitchSaveReplacing` |
| `internal/app/activation.go:336` `Process.Stop` previous | `StopPrevious` |
| `internal/app/activation.go:366-382` pending launching and `Process.Launch` candidate | `SwitchSaveLaunching`, `SwitchLaunchCandidate` |
| `internal/app/activation.go:401-455` pending activating/identity, verify, committing, committed record and clear pending | `SwitchSaveActivating`, `SwitchVerify`, `SwitchSaveCommitting`, `SwitchSaveCommitState`, `SwitchClearPending` |
| `internal/app/activation.go:191-230` `cleanupFailedActivation` (stop candidate, clear pending, leave previous stopped, never relaunch) | `FailureCleanup` |
| `internal/app/cleanup.go:87` `inspectOwnedProcesses` generation-path discovery, `internal/app/doctor.go:544` `doctorInterrupted` (read-only) | `Discoverable(p)` evidence and comment; no mutating action |
| `internal/app/stop.go:32` `StopDetailed` clean-slate discovery, partial cleanup, evidence/instance clearing, DNS cleanup, pruning | `Stop`, `Discoverable(p)` |
| `internal/state/state.go:77` `Save`, `:115` `SavePending`, `:133` `ClearPending`, `internal/state/files.go` `writeAtomic`/`ListGenerations` | every `*Save*`, `*Persist*`, `*Clear*` action; atomic file replace is one model step |
| `internal/mihomo/process.go:112` `Launch`, `:269` `LocateAll`, `:400` `Stop`, `internal/platform/process_args_*.go` `ListCommandLines` | `SwitchLaunchCandidate`, `StopPrevious`, `Stop`, `Discoverable(p)` runtime-path lookup, `Crash` leaves live processes intact |

Sync commit: `da4d994131f08ae57163242fdce97c0e1a58feb8`.

Before trusting this verification on another commit, run:

```sh
git diff da4d994131f08ae57163242fdce97c0e1a58feb8..HEAD -- \
  internal/app/activation.go internal/app/cleanup.go internal/app/doctor.go \
  internal/app/mutation.go internal/app/switch.go internal/app/restart.go \
  internal/app/start.go internal/app/stop.go internal/app/status.go \
  internal/state/state.go internal/state/files.go \
  internal/platform/process_args_darwin.go internal/platform/process_args_linux.go \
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
- `process` mutant removes the candidate generation from `gens` in
  `SwitchPrepare` so a launched candidate has no known generation runtime path;
  TLC catches `ProcessDiscoverability` at TLC exit 12.

If a mutant is reported `MISSED`, the model or invariant was weakened. If the
pattern is not found, the model text changed and the mutant needs updating.

## Scope and bounds

Bounds in `spec/selection.cfg` and `spec/process.cfg`: `MaxGen = 3`,
`MaxPid = 6`, one initial running `work` deployment on generation 0, two
providers named `work` and `travel`.

Modelled: the all-success path of a running provider switch; crash at every
action boundary; one live process token per launch; `state.json`, `gens` and
`pending.json` writes/clears; generation runtime-path registration before
launch; live failure cleanup that stops the candidate and leaves the previous
deployment stopped without relaunch; read-only doctor evidence; stop cleanup
removing every discoverable live process, clearing pending evidence and
instance, and pruning generations to the committed deployment; stale pending
evidence; idempotent stop with no discoverable live processes.

Not modelled: DNS ownership and `dns.json`; stopped switch; `start`; `restart`;
health/verification, stop, launch, or inspection failure branches beyond the
single `FailureCleanup` action; ambiguous or foreign process identity (stop
refuses to signal them, which the Go tests cover); privilege/TUN; port
conflicts; generation directory allocation details and file permissions;
external process exit or PID reuse; concurrent commands (excluded by the OS
lock); real controller/proxy health; CLI output and status formatting. A pass
covers the bounded model only, not the whole system.
