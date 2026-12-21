# Diagnostics

Diagnostics let a user inspect binary, paths, permissions, policy, cache,
conflicts, recovery, DNS, and TUN state without changing anything, and report
recovery and status outcomes through stable exit codes and JSON.

## Sub-features

- `doctor-warning-before-selection` reports ambiguous selection and missing caches as warnings while exiting `0`.
- `doctor-readonly` leaves state, cache, and files untouched.
- `doctor-permission-failure` reports a non-private file with exit `1` and does not repair it.
- `recover-clean` reports nothing to recover when no pending operation exists.
- `status-exit-codes` exits `1` when stopped while still emitting one JSON document.

## How to get to it (user POV)

- Run `mio doctor [--json]` to inspect readiness and configuration.
- Run `mio recover` after an interrupted operation.
- Run `mio status [--json]` to check whether the runtime is running and healthy.

## Driving it with mio-verify

Preconditions:

- `$HARNESS doctor` reports `DOCTOR OK`.
- The run is fresh and stopped; `work` and `travel` are configured with no selection and no cache.
- `eval "$($HARNESS env)"` has been run.

- **Doctor reports warnings before selection.** Run `$HARNESS capture doctor-before -- doctor --json`. Exit code is `0`; JSON checks include `permissions: pass`, `conflicts: pass`, `recovery: pass`, `policy: warning` (detail mentions `provider selection is unresolved` and `travel, work`), `cache: warning` (both caches missing), `dns: info` (managed system DNS disabled), and `tun: info` (TUN is not enabled).
- **Doctor changed nothing.** Run `find "$STATE_DIR" -mindepth 1 -print > "$ARTIFACTS_DIR/doctor-before/state-files-after.txt"`; the file is empty. Run `$HARNESS capture doctor-list -- provider list --json`; `selected_provider` is `null`, both caches still report `exists: false`. `test ! -e "$UPSTREAM_HOME/proxy_providers/work.yaml"` exits `0`.
- **Doctor detects a permission fault without repairing it.** Run `chmod 644 "$CONFIG_DIR/mio.yaml"` then `$HARNESS capture doctor-permission-fail -- doctor --json || true`. Exit code is `1`; JSON checks have `permissions: fail` with detail naming `mio.yaml permissions 0644, want 0600`; stderr includes `doctor found operational failures`. Confirm no repair: `stat -f '%Lp' "$CONFIG_DIR/mio.yaml"` (macOS) or `stat -c '%a'` (Linux) still prints `644`.
- **Restore permissions and confirm recovery of the check.** Run `chmod 600 "$CONFIG_DIR/mio.yaml"` then `$HARNESS capture doctor-restored -- doctor --json`. Exit code is `0`; JSON `permissions: pass`. Run `$HARNESS doctor`; it prints `DOCTOR OK`.
- **Clean recover succeeds.** Run `$HARNESS capture recover-clean -- recover`. Exit code is `0`; stdout is `Nothing to recover`; `find "$STATE_DIR" -name pending.json` prints nothing.
- **Stopped status exits 1 with JSON.** Run `$HARNESS capture status-stopped -- status --json || true`. Exit code is `1`; stdout is one JSON object with `running: false`, `healthy: false`, `selected_provider: ""`, `deployed_provider: ""`, a `process: fail` check (`no managed instance`), and a `selection: warning` check for the ambiguous providers; stderr says `mio is not running`.
- **Proof.** Artifacts under `$ARTIFACTS_DIR/doctor-*/`, `recover-clean/`, and `status-stopped/` contain the JSON documents, stdout, stderr, and exit codes showing the fault detection and restoration.

## Gotchas

- `doctor --json` emits one JSON document on stdout even when it exits `1`; parse stdout, do not assume stdout is empty on failure.
- Warnings do not fail doctor: unresolved selection and missing caches before any switch are warnings with exit `0`. Only `fail` checks produce exit `1`.
- Always restore `chmod 600 "$CONFIG_DIR/mio.yaml"` after the permission-fault bullet; leave the fixture in a doctor-clean state before other journeys.
- `doctor` is read-only and never repairs permissions, caches, or pending operations. Do not expect it to fix the fault it reports.
- `status --json` exits `1` while stopped even though stdout is valid JSON; use `|| true` when asserting the stopped case.
- `mio recover` is only for interrupted mutations. On a clean run it prints `Nothing to recover`; do not hand-create `pending.json` to simulate a crash without following a dedicated recovery test procedure.
