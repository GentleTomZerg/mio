# mio verification map

This directory is the maintained source for verifying user-facing behavior of
`mio`. Read the index before driving the app, then use the matching feature
file as the recipe.

## Baseline preconditions

- Run from `/Users/tom/Projects/mio`.
- Create a disposable run with
  `.agents/skills/verify-mio/scripts/mio-verify up --run-id <id>` and load its
  environment with `eval "$(.agents/skills/verify-mio/scripts/mio-verify env)"`.
- Set `HARNESS=.agents/skills/verify-mio/scripts/mio-verify`.
- Run `$HARNESS doctor` and require `DOCTOR OK`.
- The seeded fixture has two providers (`work`, `travel`), no selection, no
  provider cache, `tun.enable: false`, `dns.manage: false`, one direct proxy
  per provider, and a local fixture HTTP server for provider documents and the
  health probe.
- Never drive a real `~/.config/mio`, `~/.local/state/mio`, or `~/.config/mihomo`
  instance with this harness, and never share one run directory between
  concurrent drivers.

## Driving conventions

- Start every recipe from the baseline state unless its preconditions say
  otherwise.
- Run CLI actions through `$HARNESS capture NAME -- <mio args...>` so command,
  stdout, stderr, and exit code are preserved under `$ARTIFACTS_DIR/NAME/`.
- Expected failures still return nonzero from `capture`; use `|| true` when
  the journey asserts the failure.
- Use `$MIXED_PORT` for the local proxy and `$HTTP_PORT` for the fixture HTTP
  server after `eval "$($HARNESS env)"`.
- Treat every command as literal. Keep quoted names and flags unchanged.
- Restore the baseline scratch state only by starting a fresh run; do not
  hand-edit `state.json` or provider caches to force a result.

## Proof and skip reporting

- Capture the action and the resulting state, not only the final screen.
- CLI proof includes command, stdout, stderr, and exit code from `capture`.
- Mutation proof includes a read-only second view of stored state
  (`status --json`, `provider list --json`, `state.json`, generation files,
  cache contents) and a real proxy request where forwarding is relevant.
- Copy scratch-resident evidence (state, runtime YAML, logs) under
  `$ARTIFACTS_DIR/<feature>/` before `$HARNESS down`; cleanup removes scratch
  and preserves artifacts.
- Record the feature ID and entry point used with every artifact.
- Report an unreachable path with the attempted command and unmet
  precondition. Do not report a skipped entry point as verified through a
  different path.
- Do not claim TUN, sudo elevation, managed system DNS, or Linux-only behavior
  from this fixture: they are disabled here.
- Provider nodes are `type: direct` under `MATCH,DIRECT`; proxy proof covers
  mixed-port forwarding and real mihomo process health, not remote node
  protocols or routing rules.

## Feature entry contract

Each feature file starts with an H1 title and one paragraph describing the
user-visible behavior. It then uses exactly four H2 sections in this order.

1. `Sub-features` lists short IDs with one line for each behavior.
2. `How to get to it (user POV)` lists every user entry point.
3. `Driving it with mio-verify` starts with `Preconditions:` and uses labeled
   bullets that pair each user action with an exact command and observable
   result.
4. `Gotchas` lists traps that can waste or invalidate a verification run.

## Features

- [Provider selection](./provider-selection.md) covers `init`, provider
  listing/showing, ambiguity, and `provider switch` selection persistence.
- [Runtime lifecycle](./runtime-lifecycle.md) covers `start`, forwarding,
  `restart`, temporary deployments, conflicts, `stop`, and clean `recover`.
- [Config imports](./config-imports.md) covers offline `config validate`,
  `config explain` before and after cache preparation, and `config build`.
- [Diagnostics](./diagnostics.md) covers read-only `doctor` passes/warnings,
  permission fault detection without repair, and clean `recover`/status exit
  codes.
