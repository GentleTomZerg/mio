# Provider selection

Provider selection lets a user seed example config files, inspect configured
providers and their cache state, and choose exactly one provider for the next
ordinary start without silently picking by YAML order.

## Sub-features

- `provider-init-print` prints the seeded examples without writing files or reading private values.
- `provider-init-seed` writes missing `base.yaml`, `providers.yaml`, and `mio.yaml` with private permissions.
- `provider-ambiguous` reports an ambiguous selection instead of choosing between multiple providers.
- `provider-list-show` lists providers and describes one provider with credentials redacted.
- `provider-switch` prepares the cache, validates the runtime, and persists the selection while stopped.

## How to get to it (user POV)

- Run `mio init [--print]` to seed or preview config files.
- Run `mio provider list [--json]` and `mio provider show NAME [--json]` to inspect providers.
- Run `mio provider current [--json]` to see the choice for the next start.
- Run `mio provider switch NAME` to change the persisted selection.

## Driving it with mio-verify

Preconditions:

- `$HARNESS doctor` reports `DOCTOR OK`.
- The run is fresh: `work` and `travel` are defined, nothing is selected, and no runtime is running.
- `eval "$($HARNESS env)"` has been run.

- **Init preview writes nothing.** Use a fresh temp directory under scratch. Run `TMP="$(mktemp -d "$SCRATCH_DIR/init-print.XXXXXX")" && MIO_CONFIG_DIR="$TMP/config" MIO_STATE_DIR="$TMP/state" "$MIO_BIN" --config-dir "$TMP/config" init --print | tee "$ARTIFACTS_DIR/provider-selection/init-print.txt"`. Exit code is `0`; output contains `# ===== base.yaml =====`, `providers.yaml`, and `mio.yaml`; `find "$TMP" -type f` prints nothing.
- **Init seed creates private files.** In a fresh temp directory run `TMP="$(mktemp -d "$SCRATCH_DIR/init-seed.XXXXXX")" && MIO_CONFIG_DIR="$TMP/config" MIO_STATE_DIR="$TMP/state" "$MIO_BIN" --config-dir "$TMP/config" init | tee "$ARTIFACTS_DIR/provider-selection/init-seed.txt"`. Exit code is `0`; stdout contains `created` for `base.yaml`, `providers.yaml`, and `mio.yaml`; `ls -l "$TMP/config"` shows `mio.yaml`, `providers.yaml`, `base.yaml` with `-rw-------` (0600).
- **Ambiguous selection is refused.** Run `$HARNESS capture provider-current-ambiguous -- provider current --json || true`. Exit code is `1`; stderr says `provider ambiguous: multiple providers are available (travel, work)`; stdout is empty.
- **List shows both providers unselected.** Run `$HARNESS capture provider-list -- provider list --json`. Exit code is `0`; JSON has two providers named `travel` and `work`; `selected_provider` is `null`; `deployed_provider` is `null`; both cache `exists` values are `false`.
- **Show redacts the provider URL.** Run `$HARNESS capture provider-show -- provider show work --json`. Exit code is `0`; JSON name is `work`, type is `http`, `url` ends in `<redacted>`, and `imports` contains `{path: hosts, mode: merge, required: false}`.
- **Switch prepares and selects.** Run `$HARNESS capture provider-switch -- provider switch work`. Exit code is `0`; stdout is `Selected provider work (generation 0000001, stopped)`. Copy stored state: `cp "$STATE_DIR/state.json" "$ARTIFACTS_DIR/provider-selection/state.json"`; it shows `selected_provider: work` and deployment `{provider: work, generation: 0000001}`.
- **Cache was prepared by the switch.** Run `$HARNESS capture provider-explain -- config explain --provider work --json`. Exit code is `0`; `cache.exists` is `true`; the `hosts` rule outcome is `added` with `additions: 1`.
- **Current reports the persisted selection.** Run `$HARNESS capture provider-current -- provider current --json`. Exit code is `0`; JSON has `selected_provider: work`, `source: persisted_selection`, `deployed_provider: null`.
- **Proof.** Run `$HARNESS capture provider-list-after -- provider list --json`. `work` shows cache `exists: true`, `selected: true`, and `deployed: true`; `travel` still shows cache `exists: false`, `selected: false`, and `deployed: false`; `deployed_provider` is `work`. Artifacts under `$ARTIFACTS_DIR/provider-selection/` and `$ARTIFACTS_DIR/provider-*/` show the before/after state.

## Gotchas

- `provider switch` while stopped does not start mihomo. Do not expect `status` to report running after only a switch.
- The pre-selection run intentionally has a policy `warning` in `mio doctor` and a missing-cache warning; those are warnings, not doctor failures.
- `provider current --json` exits `1` while selection is ambiguous; `provider list --json` still exits `0` and shows `selected_provider: null`.
- Run `mio init` only against a temp directory under `$SCRATCH_DIR`. Running it with `--config-dir "$CONFIG_DIR"` would seed only missing files but is unnecessary for this journey.
- `provider show` redacts URL paths as `<redacted>`; assert the redaction, not the fixture port.
- Credentials are not present in the fixture; still do not copy real `providers.yaml` or runtimes into artifacts on other machines.
