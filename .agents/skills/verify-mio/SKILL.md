---
name: verify-mio
description: Verify changes to mio, the Go CLI that owns one mihomo runtime, by driving real mio commands against an isolated config, state, upstream home, local provider fixture, and real mihomo process. Use when proving mio CLI behavior end to end, reproducing a runtime lifecycle bug, or checking config/provider/diagnostics commands.
---

# Verify mio

`mio` is a short-lived CLI with a primary terminal surface. It builds a
mihomo runtime for one provider, launches and owns a real mihomo process, and
checks readiness and proxy forwarding. The verification harness drives the
built `./bin/mio` against an isolated scratch directory, a local HTTP fixture
serving provider documents and a probe endpoint, and a real `mihomo` binary.
TUN and managed DNS are disabled in the fixture.

## Launch

Run from the repository root (`/Users/tom/Projects/mio`):

```sh
HARNESS=.agents/skills/verify-mio/scripts/mio-verify
$HARNESS up --run-id "verify-$(date +%Y%m%d-%H%M%S)"
eval "$($HARNESS env)"
```

`up` builds `./bin/mio` with `make build`, allocates three free loopback
ports, creates a private scratch tree under
`${MIO_VERIFY_ROOT:-${TMPDIR:-/tmp}/mio-verify}/<run-id>/scratch/` (mode
0700/0600), starts a Python HTTP fixture server, and records its PID. The
fixture serves:

- `http://127.0.0.1:$HTTP_PORT/work.yaml` — one direct proxy plus
  `hosts.verify.internal: 127.0.0.1`.
- `http://127.0.0.1:$HTTP_PORT/travel.yaml` — one direct proxy.
- `http://127.0.0.1:$HTTP_PORT/ok` — returns `200 ok` for the health probe.

The generated config has two providers (`work` with an optional
`hosts: merge` import rule, and `travel`), no selection, `mixed-port` on the
allocated port, controller on loopback, `tun.enable: false`, `dns.enable:
false`, `dns.manage: false`, and `rules: [MATCH,DIRECT]`. `mio.yaml` points
`mihomo.home` at the scratch upstream home and the probe at the fixture.

The app is ready when `up` prints `READY` with the run paths and
`$HARNESS doctor` prints `DOCTOR OK`. There is no long-running mio server to
supervise: each `mio` command exits, and an owned mihomo process exists only
after `mio start`.

Teardown:

```sh
$HARNESS down
```

Isolation: never point the harness or `mio` at `~/.config/mio`,
`~/.local/state/mio`, or `~/.config/mihomo`. Every run gets its own
`MIO_CONFIG_DIR`, `MIO_STATE_DIR`, `mihomo.home`, and loopback ports, so
concurrent runs with different run IDs can coexist. Do not double-drive one
run directory (two agents sharing one scratch tree would fight over
`state.json`, `pending.json`, and the owned process). `doctor` refuses if the
configured paths are outside the run's scratch tree.

## Doctor

```sh
$HARNESS doctor
```

One read-only check that answers whether this run is worth driving:

- `bin/mio version` matches `git describe --tags --always --dirty`.
- The fixture server PID is alive and both `/work.yaml` and `/ok` respond.
- `mio doctor --json` succeeds (exit 0; warnings allowed): `binary`, `paths`,
  `permissions`, `conflicts`, and `interrupted` pass; `policy` is `pass` or
  `warning`; `cache` is `pass`, `warning`, or `info`; `dns` and `tun` are
  `info`.
- If a deployment is running, `status --json` reports a live PID and (when
  `lsof` exists) that PID owns `CONTROLLER_PORT`.

Artifacts land in `$ARTIFACTS_DIR/doctor/`, with each invocation also copied to
`$ARTIFACTS_DIR/doctor/history/<timestamp>-<pid>/`. A nonzero exit explains
exactly which check failed. Run this first whenever a command misbehaves or the repo
changed since the run was created (rebuild with a fresh run if the build
version is stale).

## Drive

Every `mio` invocation must carry the run config. The easiest form is:

```sh
$HARNESS capture <artifact-name> -- <mio args...>
```

It runs `$MIO_BIN --config-dir "$CONFIG_DIR" <args>` and writes
`cmd.txt`, `stdout.txt`, `stderr.txt`, and `exit.txt` to
`$ARTIFACTS_DIR/<artifact-name>/`, then exits with the command's code. The
nonzero exit for expected failures is preserved, so append `|| true` when the
proof expects failure.

For direct commands after `eval "$($HARNESS env)"`, `MIO_CONFIG_DIR` and
`MIO_STATE_DIR` are exported, so `mio status --json` works without flags. The
proxy is reachable at `127.0.0.1:$MIXED_PORT`:

```sh
curl -fsS -o "$ARTIFACTS_DIR/<feature>/proxy-body.txt" \
  -w '%{http_code}\n' -x "http://127.0.0.1:$MIXED_PORT" \
  "http://127.0.0.1:$HTTP_PORT/ok"
```

The local HTTP fixture stands in for the external subscription URL and the
public probe destinations — both are production network boundaries, not
internal setters. Everything inside mio (config assembly, mihomo validation,
process launch, controller/provider readiness, proxy forwarding, state files,
interrupted-state cleanup) is real.

The feature map in `features/README.md` lists user paths and exact commands.
Use it before inventing a journey.

## Evidence

Proof artifacts live at:

```text
${MIO_VERIFY_ROOT:-${TMPDIR:-/tmp}/mio-verify}/<run-id>/artifacts/
```

`$ARTIFACTS_DIR` points there; `manifest.txt` records run ID, build and
mihomo versions, ports, fixture PID, and start time. Each proof directory
names the feature and entry point.

Proof standards:

- Drive the real user path (`mio` CLI commands and the real owned mihomo
  process); do not substitute internal test endpoints or call test-only code.
- Capture the action and the resulting state: command, stdout, stderr, exit
  code, plus the following `status --json` or read-only listing.
- Record side effects alongside visible output. Inspect
  `$STATE_DIR/state.json`, `$STATE_DIR/generations/<id>/runtime.yaml`,
  `$STATE_DIR/logs/mihomo.log`, the provider cache under
  `$UPSTREAM_HOME/proxy_providers/`, the fixture log, and a real request
  through `$MIXED_PORT` with `curl`.
- Capture `state.json`, relevant log excerpts, and built runtime YAML into
  `$ARTIFACTS_DIR/<feature>/` before cleanup; cleanup deletes scratch state.
- Report a failed journey with the attempted command and the unmet
  precondition. Do not weaken a journey to make it pass.
- The fixture contains no real provider credentials. Do not copy real
  secret-bearing runtimes into artifacts in other environments.
- Unverified on this harness: privileged TUN launch (sudo), macOS managed DNS
  changes through `networksetup`, Linux-specific DNS behavior, real remote
  subscription endpoints and activation gates (401/403), live node protocols
  (the fixture provider nodes are `type: direct` under `MATCH,DIRECT`, so the
  proxy check proves mixed-port forwarding, not a remote node), and
  admin-relevant crash timing. Those need a disposable machine or VM.

## Cleanup

```sh
$HARNESS down
```

Cleanup calls `mio stop`, verifies `status --json` reports not running, kills
only the recorded fixture HTTP server PID, removes the scratch tree, and keeps
`artifacts/`. It never kills by process name. If the owned process survives,
cleanup leaves scratch in place, exits nonzero, and names the artifact and
status files to inspect — resolve that before removing anything manually. Run
cleanup after failed iterations too. After `down`, confirm the proof directory
still exists (the command prints `artifacts preserved: ...`).

## Helpers

All helpers ship in executable `.agents/skills/verify-mio/scripts/mio-verify`:

| Invocation | Purpose |
| --- | --- |
| `$HARNESS up [--run-id ID]` | Build, scaffold isolated run, start fixture server, print `READY` and paths. |
| `$HARNESS env` | Print `export` lines for the current run; use with `eval "$(...)"`. |
| `$HARNESS doctor [--run DIR]` | Read-only readiness check described above. |
| `$HARNESS capture [--run DIR] NAME -- <mio args>` | Run `mio`, save command/stdout/stderr/exit under `artifacts/NAME/`, return its exit code. |
| `$HARNESS where [--run DIR]` | Print run directory and artifact path. |
| `$HARNESS down [--run DIR]` | Stop owned process, kill recorded fixture PID, remove scratch, preserve artifacts. |

The helper resolves the current run from `$MIO_VERIFY_ROOT/current` or
`MIO_VERIFY_RUN`; pass `--run DIR` to target another run.
