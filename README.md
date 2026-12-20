# mio

`mio` builds a mihomo runtime for one provider, owns the process that runs it
and checks that traffic can actually pass through it. It is a short-lived CLI
for macOS and Linux: each command does its work and exits. There is no daemon.

- **One provider per runtime.** Provider credentials stay in one private file.
  Every runtime contains exactly one provider; no mio metadata reaches mihomo.
- **Conservative changes.** Every mutation prepares and validates a new
  runtime before disturbing a working deployment. Unhealthy candidates are
  rolled back.
- **Owned resources.** mio signals only the mihomo process it launched and
  restores the system DNS settings it changed.
- **Crash-safe state.** Mutations record durable intent first, so an
  interrupted switch or stop can be recovered instead of guessed at.

## How it works

mio turns three inputs into one runtime:

1. `base.yaml` holds native mihomo settings — ports, groups, rules, TUN, DNS,
   local hosts — with an empty `proxy-providers` section.
2. `providers.yaml` declares one or more named providers and, per provider,
   explicit **import rules** saying which fields may be lifted from that
   provider's cache into the runtime.
3. The **provider cache** is the native provider document mihomo downloads to
   the shared upstream home.

```mermaid
flowchart LR
  base["base.yaml"] --> build["build runtime"]
  cache["provider cache"] --> build
  providers["providers.yaml<br/>provider + import rules"] --> build
  build --> generation["new generation<br/>generations/0000042/runtime.yaml"]
  generation --> validate["mihomo validation"]
  validate --> process["one owned mihomo process"]
  process --> checks["readiness and proxy checks"]
```

A runtime is assembled in a fresh generation directory and never edited after
validation. start, restart and switch follow the same pattern: prepare the
provider cache if needed, build and validate a generation, record what is
about to change, then start or replace the owned process and verify it. Only
after critical checks pass does mio commit the new deployment. On failure the
previous deployment is restored when possible; if not, recovery evidence is
kept for `mio recover`.

Two choices are deliberately separate:

- **Selection** is the provider used by the next ordinary start or restart.
  Only `mio provider switch NAME` changes it.
- **Deployment** is the provider and generation mio has committed as its
  runtime. A deployment can exist while stopped. A running process is verified
  separately and may briefly differ from the selection after a temporary
  start or restart.
- Passing `--provider NAME` to `start` or `restart` creates a **temporary
  deployment**. It does not change the selection.

mio keeps its private data in the state directory:

```text
~/.local/state/mio/
├── state.json              committed selection, deployment and process identity
├── pending.json            in-flight mutation intent, used for recovery
├── dns.json                original and applied managed DNS for one service
├── mio.lock                nonblocking kernel lock for mutations
├── logs/
│   └── mihomo.log          owned process log (also used to verify TUN startup)
└── generations/
    └── 0000042/
        └── runtime.yaml    immutable runtime built for one provider
```

mio checks launch identity before signaling anything: PID, executable, start
token and arguments must match the recorded owned process. An unrelated
mihomo process is never adopted or stopped. On macOS, mio records the original
resolver configuration in `dns.json` before changing a network service and
restores it on stop. Linux leaves system DNS untouched.

## Quickstart

Prerequisites: the Go toolchain, and a `mihomo` binary on `PATH` (or
`mihomo.binary` in `mio.yaml`).

```sh
make build        # build ./bin/mio
make install      # install to ~/.local/bin/mio
# or
go install ./cmd/mio
```

Seed the configuration directory:

```sh
mio init
```

This creates missing files in `~/.config/mio/` with owner-only permissions and
preserves existing ones: `base.yaml`, `providers.yaml` and `mio.yaml`.
`mio init --print` prints the embedded examples without writing or reading
private values. The seeded `base.yaml` is an editable starting point; its
Chinese proxy-group names are examples that your rules and groups can change.

Replace the empty `proxy-providers: {}` in `~/.config/mio/providers.yaml`
with your own providers. A minimal two-provider example:

```yaml
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work
    path: ./proxy_providers/work.yaml
    interval: 3600
    header:
      User-Agent: ["clash.meta"]
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
        dns.nameserver: replace
  travel:
    type: http
    url: https://example.invalid/travel
    path: ./proxy_providers/travel.yaml
    interval: 7200
```

Use distinct cache paths and real provider URLs/headers. `work` imports the
provider cache's `hosts` and `dns.nameserver` fields; `travel` imports nothing
and contributes only nodes. Import rules never touch `proxy-providers`, and
`x-mio` is stripped from the runtime.

Check the configuration offline:

```sh
mio config validate --provider work
```

On a fresh machine this can report a missing required import because no
provider cache exists yet. That is expected: the cache is prepared by a
switch, start or restart. If a provider URL answers 401 or 403 until you
activate the subscription on the provider's website, mio reports an actionable
preparation error, keeps any warm cache and lets you retry after activation.

Select a provider and run it:

```sh
mio provider switch work
mio start
mio status
```

With the proxy stopped, `provider switch` prepares and validates the runtime
and commits the selection without launching a process. `start` launches the
selected deployment and waits for readiness. `status` reports the live
process, generation and checks; it exits non-zero when stopped or unhealthy.

Try another provider without changing the selection:

```sh
mio restart --provider travel   # replaces the running process only
mio provider current
mio restart                     # back to the selected provider, work
```

Illustrative output of `provider current` while the temporary deployment runs:

```text
work (persisted selection)
Running provider: travel (deployed, different from selection)
```

`start --provider NAME` does the same temporary deployment when nothing is
running. If a different provider is already running, `start --provider`
returns a conflict and suggests `restart --provider` or `provider switch`.

Apply edits to `base.yaml` or `mio.yaml` by inspecting and replacing:

```sh
# edit ~/.config/mio/base.yaml
mio config explain --provider work
mio restart
```

There is no live reload. `config explain` shows cache age and each import
rule's outcome without printing values; `restart` builds a fresh generation
and replaces the process. `mio stop` stops only the owned process, reconciles
leftover state and restores managed DNS.

### Optional preferences

`mio.yaml` accepts these settings; omit any to keep the defaults:

```yaml
default-provider: work
mihomo:
  binary: mihomo
  home: ~/.config/mihomo
health:
  startup-timeout: 20s
  probe-timeout: 5s
  probes:
    - https://www.gstatic.com/generate_204
    - https://www.youtube.com
dns:
  manage: true          # default: true on macOS, false on Linux
  network-service: auto
  server: 198.18.0.2
```

Configuration paths resolve in this order: `--config-dir`, `MIO_CONFIG_DIR`,
`$XDG_CONFIG_HOME/mio`, then `~/.config/mio`. State resolves from
`MIO_STATE_DIR`, `$XDG_STATE_HOME/mio`, then `~/.local/state/mio`. The upstream
home defaults to `~/.config/mihomo`. See
[docs/configuration.md](docs/configuration.md) for precedence, import policy
grammar and merge semantics.

## What the commands mean

### Configuration — offline, does not touch process, selection, DNS or cache

| Command | Meaning |
| --- | --- |
| `mio init [--print]` | Seed missing `base.yaml`, `providers.yaml` and `mio.yaml` from embedded examples. Existing files are kept. `--print` displays them without writing. |
| `mio config build [--provider NAME] [--output FILE]` | Assemble the runtime offline and print a summary. The runtime is not written unless `--output` is given; that file is created with mode 0600 and must be outside managed generations. |
| `mio config validate [--provider NAME]` | Check inputs, selection, import policy, cache availability, import outcomes and assembled structure offline: exactly one provider, no private metadata. It does not run upstream mihomo validation, which happens during activation. |
| `mio config explain [--provider NAME]` | Show cache provenance and age, each rule's result, skips, conflicts and required failures without values. Supports `--json`. |
| `mio version` | Print the mio build version without loading configuration. |

`--provider` on config commands and `start`/`restart` is explicit input. Without
it, provider resolution uses persisted selection, then `default-provider`, then
the sole defined provider. If several providers exist and none is chosen, mio
lists them and asks you to run `mio provider switch NAME`; it never guesses by
file order or falls through from a missing name.

### Providers — choosing and inspecting

| Command | Meaning |
| --- | --- |
| `mio provider list` | Show each provider's type, whether it is selected and deployed, and cache age or absence. Supports `--json`. |
| `mio provider current` | Show the provider chosen for the next ordinary start, its source, and the running provider when it differs from the selection. Supports `--json`. |
| `mio provider show NAME` | Describe one provider's type, redacted URL and headers, cache and import rules. Supports `--json`. |
| `mio provider switch NAME` | Prepare the provider cache if needed, build and validate, and make `NAME` the selection. If running, replace the owned process and commit only after critical health checks pass; a failure restores the previous deployment and exits non-zero. If stopped, commit selection and deployment without launching. This is the only command that changes persisted selection. |

### Runtime — starting, replacing and stopping one owned process

| Command | Meaning |
| --- | --- |
| `mio start [--provider NAME]` | Ensure the requested deployment is running and healthy. Against the same healthy deployment it is a no-op. Missing or stale process evidence is reconciled. A different provider already running is a conflict; use `restart` or `switch`. `--provider` starts a temporary deployment and does not change selection. |
| `mio restart [--provider NAME]` | Build a fresh generation and replace the owned process, starting it if stopped. Never changes persisted selection: without `--provider` it resolves the current selection; with `--provider` it runs a temporary deployment. |
| `mio stop` | Stop only the verified owned process, restore managed DNS and reconcile leftover state. Succeeds cleanly if already stopped, including pending DNS or recovery cleanup. |
| `mio status` | Read-only report: running/healthy, selected and deployed provider, generation, PID, uptime, checks, warnings and whether recovery is needed. Uses shorter bounded probes than startup. Supports `--json`; exits 1 when stopped or unhealthy. |

### Inspection and recovery

| Command | Meaning |
| --- | --- |
| `mio doctor` | Read-only inspection of binary availability, paths, permissions, policy, cache, conflicts, pending recovery, DNS ownership and TUN. Never fetches, elevates, writes or repairs. Supports `--json`; exits 1 on failures. |
| `mio recover` | Reconcile an interrupted operation from pending evidence: restore the previous deployment, complete cleanup, or report unresolved ownership. Fix the cause reported by `doctor` first. On a clean system it reports nothing to recover. |

Failed mutations recover automatically when they can. If recovery also fails,
mio retains the evidence, and the error directs you to `mio doctor` first and
`mio recover` after correcting the cause. A later mutation may also finish an
unambiguous interruption. `status` and `doctor` only report pending recovery;
they never mutate.

### Automation

Inspection commands accept `--json`: `status`, `doctor`, `provider list`,
`provider current`, `provider show` and `config explain`. Each emits one JSON
document on stdout, even for a completed unhealthy check. Human progress,
errors and `--verbose` diagnostics go to stderr.

Exit codes: `0` for success including warnings, `1` for operational failure
(including stopped or unhealthy `status`, failed `doctor`, and a failed switch
even when rollback succeeded), `2` for usage errors.

## Scope and platform notes

- **Platforms.** macOS and Linux. macOS manages system DNS through
  `networksetup` when `dns.manage` is enabled (the default) and restores only
  the recorded service. Linux v1 leaves system DNS alone. If an external change
  replaced the recorded DNS value, mio preserves the newer value and warns.
- **Privileges.** The seeded `base.yaml` enables TUN, so `start`, `restart`,
  `stop` and a switch against a running process authenticate through `sudo` to
  launch or signal a root mihomo. mio tries cached or NOPASSWD credentials
  first, then authenticates on your terminal; without a terminal it fails
  with guidance. A switch while stopped needs no elevation. Set
  `tun.enable: false` in `base.yaml` to run entirely unprivileged. Preparation,
  offline validation, `status` and `doctor` stay unprivileged.
- **Upstream home ownership.** mio pre-creates directories it needs under the
  shared upstream home as your user. `doctor` reports root-owned directories
  that block writes without repairing them; fix legacy ownership once with
  `sudo chown -R <user>:<group> <path>`.
- **Provider refresh.** mihomo owns provider downloads and automatic refresh.
  mio has no background updater and no live reload; cache age is advisory.
  Imported fields are rebuilt on every start, restart and switch.
- **Health.** Startup shares one deadline (20 seconds by default), waits for
  controller and provider readiness, and runs probes through the intended
  proxy endpoint. Critical failures prevent commit. A dashboard warning,
  stale cache or inapplicable optional check does not.

## Documentation

| Document | Contents |
| --- | --- |
| [GLOSSARY.md](GLOSSARY.md) | Canonical terms: selection, deployment, generation, owned process and more |
| [docs/SPEC.md](docs/SPEC.md) | CLI contract, results and acceptance criteria |
| [docs/configuration.md](docs/configuration.md) | Files, precedence, provider examples, import policy grammar and merge rules |
| [docs/lifecycle.md](docs/lifecycle.md) | Durable state, activation protocol, privileges, health, DNS and recovery rules |
| [docs/architecture.md](docs/architecture.md) | Package boundaries and internal interfaces |
| [docs/migration.md](docs/migration.md) | Build/check commands and conversion/cutover notes |
| [docs/phase-0-evidence.md](docs/phase-0-evidence.md) | Observed mihomo behavior behind the design |

## Development

```sh
make build    # build ./bin/mio with version from git describe
make test     # go test ./...
make vet      # go vet ./...
make check    # test, vet, race tests
```

Tests use fake process adapters, temporary directories and local HTTP servers;
real TUN and DNS smoke tests belong on isolated machines. Direct `go build`,
`go test`, `go vet` and `go test -race` commands work as well.
