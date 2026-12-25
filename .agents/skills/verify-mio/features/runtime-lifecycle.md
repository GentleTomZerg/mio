# Runtime lifecycle

Runtime lifecycle lets a user start a selected provider as an owned mihomo
process, verify it is healthy and actually forwarding traffic, replace it with
a fresh generation, run a temporary provider without changing selection, stop
it cleanly, and keep interrupted state inspectable and easy to clean.

## Sub-features

- `lifecycle-start` activates the selected provider and waits for process, controller, provider, and proxy checks.
- `lifecycle-status` reports running, healthy, provider, generation, PID, checks, warnings, and interrupted state.
- `lifecycle-forward` forwards a real HTTP request through the owned mixed-port proxy.
- `lifecycle-start-noop` treats a start of the same healthy deployment as a no-op.
- `lifecycle-restart` builds a fresh generation and replaces the owned process without changing selection.
- `lifecycle-temp` starts a temporary provider while leaving the persisted selection unchanged.
- `lifecycle-conflict` refuses to start a different provider while another provider is running.
- `lifecycle-stop` is the clean slate: it stops verified owned processes, restores managed DNS, clears interrupted evidence, and keeps stored selection/deployment inspectable.

## How to get to it (user POV)

- Run `mio provider switch NAME`, then `mio start`, `mio status`, and `mio stop`.
- Run `mio start --provider NAME` or `mio restart [--provider NAME]` for explicit or temporary providers.
- Run `mio doctor` to understand interrupted state, then `mio stop` to clean it before retrying.

## Driving it with mio-verify

Preconditions:

- `$HARNESS doctor` reports `DOCTOR OK`.
- The run is fresh and nothing is running.
- `eval "$($HARNESS env)"` has been run, and the fixture HTTP server is alive.

- **Select and start.** Run `$HARNESS capture lifecycle-switch -- provider switch work` then `$HARNESS capture lifecycle-start -- start`. Switch exits `0` with `Selected provider work (generation 0000001, stopped)`. Start exits `0` with `Started provider work (generation 0000002, pid <PID>)`. Save the PID from `status`: run `$HARNESS capture lifecycle-status -- status --json`, expect exit `0`, JSON `running: true`, `healthy: true`, `selected_provider: work`, `deployed_provider: work`, `generation: 0000002`, and checks `process`, `controller`, `provider`, `proxy` all `pass`.
- **Verify owned process and generation files.** Run `kill -0 "$(python3 -c "import json;print(json.load(open('$ARTIFACTS_DIR/lifecycle-status/stdout.txt'))['pid'])")"`; exit `0`. Run `test -f "$STATE_DIR/generations/0000002/runtime.yaml" && test -f "$STATE_DIR/logs/mihomo.log"`; exit `0`. Copy `cp "$STATE_DIR/state.json" "$STATE_DIR/generations/0000002/runtime.yaml" "$ARTIFACTS_DIR/lifecycle-start/"` and `cp "$STATE_DIR/logs/mihomo.log" "$ARTIFACTS_DIR/lifecycle-start/mihomo.log"`.
- **Forward real traffic.** Run `curl -fsS -o "$ARTIFACTS_DIR/lifecycle-forward/proxy-body.txt" -w '%{http_code}\n' -x "http://127.0.0.1:$MIXED_PORT" "http://127.0.0.1:$HTTP_PORT/ok" | tee "$ARTIFACTS_DIR/lifecycle-forward/http-code.txt"`. Exit code is `0`; HTTP code is `200`; `proxy-body.txt` contains `ok`. `grep -F 'GET /ok' "$RUN_DIR/fixture.log"` finds the matching request.
- **Repeat start is a no-op.** Run `$HARNESS capture lifecycle-start-noop -- start`. Exit code is `0`; stdout is `Provider work is already running (generation 0000002, pid <PID>)` with the same PID.
- **Restart replaces the process.** Run `$HARNESS capture lifecycle-restart -- restart`. Exit code is `0`; stdout is `Restarted provider work (generation 0000003, pid <NEW_PID>)`; the new PID differs from the earlier PID. Run `$HARNESS capture lifecycle-status-after-restart -- status --json`; exit `0`, `healthy: true`, `generation: 0000003`, and `state.json` deployment generation is `0000003`. Copy the new runtime and state into artifacts with `cp "$STATE_DIR/state.json" "$ARTIFACTS_DIR/lifecycle-restart/state.json" && cp "$STATE_DIR/generations/0000003/runtime.yaml" "$ARTIFACTS_DIR/lifecycle-restart/runtime.yaml"`.
- **Stop restores idle state.** Run `$HARNESS capture lifecycle-stop -- stop`. Exit code is `0`; stdout is `Stopped provider work (generation 0000003)`. Run `$HARNESS capture lifecycle-status-stopped -- status --json || true`; exit code is `1`, JSON `running: false`. Copy stored state: `cp "$STATE_DIR/state.json" "$ARTIFACTS_DIR/lifecycle-stop/state.json"`; selection is still `work` and deployment generation is still `0000003`.
- **Temporary provider leaves selection unchanged.** Run `$HARNESS capture lifecycle-start-travel -- start --provider travel`. Exit code is `0`; stdout starts `Started provider travel (generation 0000004, pid <PID>)` (a cache warning is allowed on first start). Run `$HARNESS capture lifecycle-current-temp -- provider current --json`; exit `0`, JSON `selected_provider: work` and `deployed_provider: travel`. Run `$HARNESS capture lifecycle-status-temp -- status --json`; exit `0`, `running: true`, `healthy: true`, `selected_provider: work`, `deployed_provider: travel`.
- **Conflict is refused.** Run `$HARNESS capture lifecycle-conflict -- start --provider work || true`. Exit code is `1`; stderr says `provider conflict: travel is running; use 'mio restart --provider work' or 'mio provider switch work'`.
- **Stop the temporary deployment.** Run `$HARNESS capture lifecycle-stop-temp -- stop`. Exit code is `0`; stdout is `Stopped provider travel (generation 0000004)`. `$HARNESS capture lifecycle-status-final -- status --json || true` exits `1` with `running: false`.
- **Proof.** Artifacts under `$ARTIFACTS_DIR/lifecycle-*/` contain command/stdout/stderr/exit, `state.json`, `runtime.yaml`, `mihomo.log`, `proxy-body.txt`, and `http-code.txt`; fixture log shows the forwarded request.

## Gotchas

- `status` exits `1` when stopped or unhealthy even with `--json`; capture that expected nonzero with `|| true`.
- `start` and `restart` perform real probes through `$MIXED_PORT` to `http://127.0.0.1:$HTTP_PORT/ok`. If the fixture server dies, start/restart fails and leaves the deployment stopped with DNS restored; rerun `$HARNESS doctor` or start a fresh run.
- Do not enable TUN on this fixture. TUN needs sudo and would alter the host; the fixture deliberately uses `tun.enable: false`.
- The first start of a provider whose cache was not prepared may print a cache warning while mihomo downloads it during startup; health can still pass. For deterministic evidence, run `provider switch work` first (it prepares the cache).
- A different running provider is a conflict, not an implicit switch. Stop or use `restart --provider NAME` only per the feature being proved.
- Copy `state.json`, generation runtime YAML, and logs into artifacts before `$HARNESS down`; scratch is removed on cleanup.
