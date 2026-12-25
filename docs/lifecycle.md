# Runtime lifecycle and interruption cleanup

[CLI contract](SPEC.md) · [Go boundaries](architecture.md) · [Platform probes](migration.md#phase-0--verify-external-behavior)

Mio manages one directly launched process. Mihomo owns provider downloads
and automatic refresh. No mio daemon watches the process or cache. A crash can
leave pending evidence, an owned process, or managed DNS state until `doctor`
explains it and `stop` cleans it up.

## Durable state

```text
~/.local/state/mio/
├── state.json
├── pending.json
├── dns.json
├── mio.lock
├── logs/
└── generations/
    ├── 0000041/runtime.yaml
    └── 0000042/runtime.yaml
```

Example committed state during a temporary start, with identity details
shown for illustration. Platform adapters must verify real process identity.

```json
{
  "version": 1,
  "selected_provider": "work",
  "deployment": {"provider": "travel", "generation": "0000042"},
  "previous_generation": "0000041",
  "instance": {"pid": 18274, "started_at": "2026-12-16T06:22:00Z"}
}
```

`pending.json` is interrupted-state evidence written before external actions:
operation, phase label, previous and candidate generation/provider, intended
selection and optional observed instance. It is read for diagnosis and cleanup
only; no command branches on its phase to resume or undo an earlier operation.

The deployment identifies a runtime file. Inspect the live process separately.
Retain deployment history on stop and clear the instance after confirmed exit.
A stopped switch commits a validated generation without starting a persistent
process. Rebuild on the next start so manual edits take effect.

Use private directories (0700) and files (0600). Never stage credentials under
the checkout. Allocate a unique generation, write and close it before validation,
then treat its runtime as immutable. Replace records via a same-directory
temporary file, flush and rename, syncing directory metadata where supported.
Retain the current and previous successful generations. Every launched process
carries its generation runtime path, so `doctor` and `stop` can discover it
even if a crash prevented recording its identity. `stop` prunes unreferenced
candidates only after verified processes and DNS are resolved. Generations
preserve YAML. A refreshed provider cache can still change the behavior of an
older runtime.

## Subscription preparation

| Condition | Offline build, explain or validate | Activation or switch |
| --- | --- | --- |
| Valid cache, fresh or stale | Read once and report age | Reuse immediately. Staleness is advisory. |
| No cache, optional imports | Report skipped rules | Prepare via mihomo before building. |
| No cache, required imports | Fail with field names | Prepare first, then require usable values. |
| No imports | No cache needed | Ordinary start may let mihomo fetch. Verify a switch target before touching a working deployment. |
| Missing local file | Report unavailable input | Fail with the expected location. |
| Invalid cache document | Report parse failure | Attempt isolated preparation for a remote source or fail before activation. |

A valid document missing an optional key differs from a missing document.
Use the [import rules](configuration.md#applying-a-rule) after preparation.
A failed required preparation aborts the switch even when other fields are optional.

Some provider URLs return an authorization or activation-gate failure until
the user enables the subscription on the provider's official website. Preserve
any warm cache on such failures, report a clear user-actionable preparation
error without retry loops, and allow a later retry after activation. Controller
readiness alone does not mean the provider is loaded; wait for provider
readiness separately.

Prefer a verified native one-shot operation. Otherwise run a temporary mihomo
instance with an isolated home, unique endpoints, no TUN or system DNS writes,
a bounded wait and guaranteed cleanup. Preserve native headers and download
settings. Never share the active controller or overwrite a working cache with
unverified data. Verify cache accessibility from the ordinary user. Fail clearly
if initialization needs unavailable network access or unsupported upstream
behavior. The mechanism remains subject to the phase 0 experiments.

Mihomo may refresh nodes independently of imported fields. Rebuild imports on
start, restart and switch. No promise of continuous synchronization.
Expose observed cache age so the user can decide when to restart.

## Ownership and privileges

Acquire a nonblocking OS lock for each mutation. On contention report the
operation and PID when available, then fail. The kernel lock, independent of
stale file contents, determines ownership. Read-only commands may inspect
consistent committed state and report pending evidence.

Verify PID, launch identity, executable and evidence linking the process to the
managed instance before signaling it or using its controller. Recheck identity
after waiting. A new generation always runs in a new process. A name match,
controller response or PID alone is insufficient. Refuse to adopt an unrelated
instance. Report conflicts without stopping it.

Run mio as the invoking user. Mio inspects the effective runtime and requests
elevation automatically when `tun.enable: true`; runtimes with TUN disabled
launch and stop without sudo. Preparation, offline validation, subscription
preparation, `status` and `doctor` remain unprivileged.

Use the system sudo executable with explicit absolute paths and arguments.
Try cached or NOPASSWD credentials (`sudo -n -v`) first, then authenticate on
the invoking terminal (`sudo -v`). Never store passwords or edit sudoers; when
no terminal is available and cached credentials fail, return an actionable
error. Complete preparation and authenticate before disturbing a running
deployment so a cancelled prompt leaves the previous instance serving. Keep
state, generations, logs and DNS records user-owned; stop signals a verified
root child through sudo.

A privileged launch runs mihomo as UID 0 and records its verified identity.
TUN readiness is critical: the latest startup log block must not report a TUN
startup error, and when logging is inconclusive an active matching interface
is required. Failure to bring up TUN stops the candidate, restores owned DNS
and leaves the deployment stopped; `status` and `doctor` report it.

Keep one shared, user-owned upstream home. Before launching, create directories
mio needs to write (notably `proxy_providers`) as user-owned directories so an
unprivileged cache replacement still works after privileged mihomo writes
root-owned files inside them. `doctor` reports blocking ownership without
repairing it; repair legacy root-owned directories once with an explicit
`sudo chown -R` before relying on privileged launches.

Wait for verified exit before reusing ports.

## Activation protocol

1. Lock. Refuse when interrupted evidence exists, ownership is ambiguous, or
   process discovery finds a live owned process that is not the recorded
   committed instance. Otherwise inspect the current instance and resolve the
   requested provider, including temporary selection rules.
2. Ensure subscription availability, build a generation and run upstream
   validation against the candidate. Fail before disturbing the old process.
3. Record the old deployment, selection and candidate in `pending.json`.
   Persist evidence before each external change and update observed identity
   afterward.
4. For a stopped switch, commit without launching. Otherwise start or replace
   the process as specified below. Capture and persist DNS ownership before
   applying a change. Wait for the local resolver to be usable before redirecting
   DNS.
5. Verify critical checks against the candidate. If successful, atomically
   replace `state.json` with deployment and selection together. Only switch
   changes the saved selection.
6. Clear `pending.json` after durable commit. Release the lock after cleanup.
   On failure after mutation use [failure cleanup and interrupted state](#interrupted-state-and-cleanup).

| Request | Live process | Stopped |
| --- | --- | --- |
| Start | Verify existing health, report explicit provider conflict | Prepare and launch |
| Restart | Prepare, stop, wait, launch | Start |
| Switch | Prepare, stop old, wait, launch candidate | Prepare and commit selection |
| Stop | Clean slate: stop verified owned processes, restore DNS | Clean slate; succeed if clean |

There is no live reload path and no automatic recovery of an earlier command.
Every applied rebuild replaces the owned process, so a rejected or partial
controller response can never leave a half-applied config. Stop and repeated
start succeed only when their intended state is established.

## Health policy

Use one 20-second startup deadline including retries. Wait for controller
readiness when configured, then provider readiness. Run independent checks
concurrently. Bound each proxy request to five seconds or the remaining
deadline, whichever is shorter. Retry transient failures within the shared
budget. Use a shorter bounded wait for manual status. Cancel redundant probes
after a success. Never log tokens or controller headers.

| Observation | Effect |
| --- | --- |
| Owned process missing, controller configured but unavailable, selected provider unloaded | Critical |
| All configured probes fail through the intended proxy endpoint | Critical |
| Managed macOS DNS does not match the recorded service and server | Critical |
| Dashboard unavailable or provider cache stale | Warning |
| Optional field absent or check inapplicable on this OS | Informational |

A probe success demonstrates forwarding for that request. Choose destinations
with known routing. Verify the candidate provider actually loaded independently
of the HTTP probe. Startup succeeds with warnings. Critical failures prevent
commit. Status itself never mutates the system.

## DNS ownership

On macOS resolve the configured service or detect the primary active service.
Try `networksetup` unprivileged first; retry through sudo only when the command
fails with an authorization error. Restoration follows the same path; if
restoration fails, retain `dns.json` evidence.

Persist the service identity, original mode (automatic or explicit), ordered
server list and intended applied value in dns.json before changing anything.
Retain the original snapshot across restarts and switches for the same service.
If the service changes, restore and clear the old record before managing another.
Linux v1 makes no system DNS writes.

Restore only the recorded service. If its current value equals the applied
value, restore and verify the original list or automatic mode. If already
restored, finish cleanup. If an external VPN or user changed it, preserve
the newer value and warn. If identity or current settings cannot be determined,
retain ownership evidence. Stop performs this cleanup even after a crash.

## Interrupted state and cleanup

Example durable evidence recorded before activating a switch.

```json
{
  "operation": "switch",
  "phase": "activating",
  "previous": "0000042",
  "previous_provider": "work",
  "previous_selection": "work",
  "candidate": "0000043",
  "candidate_provider": "travel",
  "intended_selection": "travel"
}
```

Record enough identity evidence to recognize a new child. Inspect state,
evidence, generations, actual process and DNS together. The phase is a report
label, not proof that an external action completed.

`doctor` is read-only. It reports interrupted evidence, verifies recorded and
pending identities, discovers live owned processes by scanning every known
generation runtime path, checks managed DNS, and gives the next ordinary
command. `status` reports the same interrupted-state vocabulary.

`stop` is the universal clean slate and is always allowed. Under the lock it:

- discovers and classifies owned processes from recorded state, pending
  evidence and all known generation runtime paths;
- stops every process whose owned identity is verified;
- never signals a foreign or ambiguous process, and preserves its evidence;
- restores managed DNS even when another process item remains ambiguous;
- clears the live instance, pending evidence and restored DNS evidence when
  verified clean;
- keeps `selected_provider`, the committed deployment and
  `previous_generation`, and prunes generations to committed plus previous;
- makes safe partial progress when one item is ambiguous, preserves evidence
  for it, exits non-zero with guidance, and is idempotent on retry.

| Evidence | Action |
| --- | --- |
| No interrupted evidence and clean recorded state | Normal command behavior. |
| Pending evidence or an unaccounted live owned process | Mutations except `stop` refuse and direct the user to `doctor` and `stop`. |
| Ambiguous or foreign process identity | Preserve evidence and leave the process untouched; clean verified artifacts; report unresolved state. |
| Uncommitted replacement after a stopped previous deployment | Stop any verified candidate, restore DNS, clear pending evidence, leave the committed deployment stopped. |
| Interrupted stop | Rerun `stop`; it completes verified cleanup and DNS restoration. |
| Failed DNS restoration | Retain DNS ownership evidence and report the failure; another `stop` retries. |

During a live command, failure cleanup handles only effects of that invocation:
stop the candidate it launched, restore DNS it changed, clear pending evidence
when cleanup proves a clean stopped baseline, and return the failed step,
provider and next ordinary command. It never relaunches the previous
deployment. A failed replacement therefore leaves the deployment stopped and
tells the user to run `mio start` or retry the switch.

When cleanup itself fails, preserve both the original error and the cleanup
error, retain interrupted evidence and direct the operator to `mio doctor`,
then `mio stop` after correcting the cause. Repeated `stop` on a clean system
succeeds without side effects.
