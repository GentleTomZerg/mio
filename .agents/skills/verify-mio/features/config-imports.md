# Config imports

Config imports let a user validate and explain the assembled runtime offline,
see each import rule's outcome, and write secret-bearing runtime YAML only to
an explicit private file.

## Sub-features

- `config-validate` checks inputs, policy, cache snapshot, imports, and assembled structure offline.
- `config-explain-before-cache` reports an optional import as skipped when the provider cache is absent, without printing values.
- `config-explain-after-cache` reports a merge addition once the provider cache exists, without printing values.
- `config-build-output` writes the assembled runtime to an explicit 0600 file outside managed generations.
- `config-no-side-effects` leaves selection, deployment, generations, and cache unchanged during inspect-only commands.

## How to get to it (user POV)

- Run `mio config validate [--provider NAME]` to check inputs offline.
- Run `mio config explain [--provider NAME] [--json]` to inspect cache provenance and rule outcomes.
- Run `mio config build [--provider NAME] [--output FILE]` to summarize or write the assembled runtime.

## Driving it with mio-verify

Preconditions:

- `$HARNESS doctor` reports `DOCTOR OK`.
- The run is fresh: no selection, no deployment, and no provider cache yet.
- `eval "$($HARNESS env)"` has been run and `$ARTIFACTS_DIR/config-imports/` exists (`mkdir -p "$ARTIFACTS_DIR/config-imports"`).

- **Validate before cache exists.** Run `$HARNESS capture config-validate-before -- config validate --provider work`. Exit code is `0`; stdout includes `import policy: ok (1 rules)`, `cache snapshot: warning (missing at ...; optional imports will be skipped)`, `imports: ok (additions=0 duplicates=0 collisions=0 conflicts=0 skips=1 warnings=0)`, and `assembled structure: ok (exactly one provider "work"; no private metadata)`. Snapshot state: `find "$STATE_DIR" -mindepth 1 -maxdepth 1 -print` shows no `state.json` and no `generations/`.
- **Explain reports skipped optional import.** Run `$HARNESS capture config-explain-before -- config explain --provider work --json`. Exit code is `0`; JSON `cache.exists` is `false`; `rules[0]` is `{path: hosts, mode: merge, required: false, outcome: skipped, reason: "source value is missing", additions: 0, failed: false}`; `summary.skips` is `1`; stdout does not contain `verify.internal` or `127.0.0.1`.
- **Prepare the cache through selection.** Run `$HARNESS capture config-switch -- provider switch work`. Exit code is `0`; stdout is `Selected provider work (generation 0000001, stopped)`; `test -f "$UPSTREAM_HOME/proxy_providers/work.yaml"` exits `0`. Record cache metadata: `ls -l "$UPSTREAM_HOME/proxy_providers/work.yaml" > "$ARTIFACTS_DIR/config-imports/cache-ls.txt" && cp "$UPSTREAM_HOME/proxy_providers/work.yaml" "$ARTIFACTS_DIR/config-imports/provider-cache.yaml"`.
- **Explain reports the merge addition.** Run `$HARNESS capture config-explain-after -- config explain --provider work --json`. Exit code is `0`; `cache.exists` is `true`; `rules[0].outcome` is `added`, `additions: 1`, `reason: "destination was absent; source value copied"`; `summary.additions` is `1` and `summary.skips` is `0`. Stdout still contains neither `verify.internal` nor `127.0.0.1`.
- **Build writes only to explicit output.** Run `$HARNESS capture config-build -- config build --provider work --output "$SCRATCH_DIR/build-output.yaml"`. Exit code is `0`; stdout includes `Provider: work`, `Summary: additions=1 duplicates=0 collisions=0 skips=0 warnings=0 conflicts=0 failures=0`, and `Output: ...build-output.yaml (mode 0600, outside managed generations)`. Run `stat -f '%Lp' "$SCRATCH_DIR/build-output.yaml"` (macOS) or `stat -c '%a'` (Linux); mode is `600`. `grep -F 'verify.internal: 127.0.0.1' "$SCRATCH_DIR/build-output.yaml"` succeeds; `grep -F 'x-mio' "$SCRATCH_DIR/build-output.yaml"` finds nothing. Copy `cp "$SCRATCH_DIR/build-output.yaml" "$ARTIFACTS_DIR/config-imports/build-output.yaml"`.
- **Build without output does not write a file.** Run `$HARNESS capture config-build-summary -- config build --provider work`. Exit code is `0`; stdout has the summary and `Output: not written (use --output FILE to write private YAML)`; `$SCRATCH_DIR/build-output.yaml` remains the only build output.
- **Inspect-only commands changed no state.** Run `$HARNESS capture config-list-after -- provider list --json`. Exit code is `0`; `selected_provider: work` and `deployed_provider: work` match after the switch; the number of generation directories under `$STATE_DIR/generations` is still `1` (`find "$STATE_DIR/generations" -mindepth 1 -maxdepth 1 -type d | wc -l` prints `1`). `mio status --json` still reports `running: false`.
- **Proof.** Artifacts under `$ARTIFACTS_DIR/config-*/` include before/after explain JSON, validate output, build output, cache file, and the built runtime YAML.

## Gotchas

- The `hosts` import is optional in the fixture. A fresh run has no cache, so `config explain` must show `skipped`, not a failure; `config validate` still exits `0`.
- `config explain` never prints values by design. Do not assert that `verify.internal` appears there; assert its outcome counts and absence of values, and verify the value in the built runtime YAML instead.
- `config build --output` writes a secret-bearing runtime in real deployments. In this fixture it only contains localhost data; on real machines never copy such output into shared artifacts. It must be written outside managed generations with mode 0600.
- `config build` without `--output` prints a summary and must not create a runtime file; do not pass an output path unless proving file output.
- These offline commands never change selection, deployment, generations, or provider cache. Preparation happens in `provider switch` (or activation); do not assume `config validate` fetches a cache.
- If the run was already switched before this journey, start a fresh run to observe the `skipped` outcome; do not delete the cache to fake it.
