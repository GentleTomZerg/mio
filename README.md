# mio

Run one mihomo proxy runtime safely from the command line on macOS and Linux.

`mio` builds a mihomo runtime for one provider, owns the mihomo process it
starts, checks that traffic can actually pass, restores the system DNS it
changed, and cleans up interrupted operations with doctor guidance and stop.
There is no daemon and no GUI:
each command does one job and exits. The owned mihomo process keeps running
until you restart or stop it.

## Why mio?

mihomo does the proxying. `mio` handles the operational work around it.

| Approach | What you get |
| --- | --- |
| Plain `mihomo` | You assemble the runtime, launch and stop the process, watch health, and remember DNS cleanup yourself. |
| GUI clients such as Clash Verge or Mihomo Party | A desktop UI and its own profile store. Good when you want buttons; less suited to terminal, script, or repo-based workflows. |
| Hand-written scripts | You can start a process. Process ownership, atomic config changes, healthy replacement, and cleanup after interruption are still your problem. |
| **mio** | A small CLI that owns one mihomo process and makes changes conservatively, with inspectable state and one clean-up command. |

What `mio` aims for:

- **One provider per runtime.** Every runtime contains exactly one provider,
  so groups and rules cannot silently reference nodes that are not loaded.
- **Never break a working deployment.** Every change builds a new immutable
  generation, validates it, replaces the process, and checks health before
  committing. Unhealthy candidates are stopped; failed activation reports the
  stopped deployment and the next ordinary command.
- **Own only what it starts.** `mio` checks launch identity before signaling
  anything, never adopts a foreign mihomo process, and restores the DNS and
  process state it owns.
- **Crash-safe and inspectable.** Each mutation records durable evidence first.
  After a crash, `doctor` explains what happened, `stop` cleans verified owned
  artifacts, and mutations refuse to stack on interrupted state.
- **Explicit, not magical.** No live reload, no hidden daemon, no guessing
  between providers when more than one exists.

`mio` is not a dashboard, a subscription service, a multi-provider
multiplexer, or a live-reload controller. If you want a desktop app with
click-to-switch profiles, a GUI client is probably a better fit.

## Quickstart

Prerequisites: a `mihomo` binary on `PATH` (or `mihomo.binary` in `mio.yaml`).
Build from source with the Go toolchain:

```sh
make install        # builds and installs ~/.local/bin/mio
# or: go install ./cmd/mio
mio init
```

`mio init` creates `~/.config/mio/base.yaml`, `providers.yaml`, and `mio.yaml`
if missing. The seeded `base.yaml` is a working starting point; edit it freely.

Put one provider in `~/.config/mio/providers.yaml` (replace the empty
`proxy-providers: {}`):

```yaml
proxy-providers:
  work:
    type: http
    url: https://example.invalid/work   # replace with your provider URL
    path: ./proxy_providers/work.yaml   # each provider needs a distinct cache path
    interval: 3600
```

Then select and run it:

```sh
mio provider switch work
mio start
mio status
```

Expected output lines (IDs and PIDs will differ):

```text
Selected provider work (generation 0000001, stopped)
Started provider work (generation 0000002, pid 12345)
```

`provider switch` prepares the provider cache, builds and validates the first
generation, and records the selection without starting it. `start` launches
the selected deployment and waits until the controller, the provider, and a
real proxy request pass. `status` prints the live state; it exits non-zero
when stopped or unhealthy.

By default the seeded `base.yaml` enables TUN, so `start`, `restart`, `stop`,
and switching a running deployment ask for `sudo` to launch or signal a root
mihomo. To run unprivileged, set `tun.enable: false` in `base.yaml`.

Stop it with:

```sh
mio stop
```

## How it works

```mermaid
flowchart LR
  base["base.yaml"] --> build["build runtime"]
  cache["provider cache"] --> build
  providers["providers.yaml<br/>provider + import rules"] --> build
  build --> generation["immutable generation"]
  generation --> validate["mihomo validation"]
  validate --> process["owned mihomo process"]
  process --> checks["readiness + proxy checks"]
```

- **Build.** `base.yaml` holds native mihomo settings (ports, groups, rules,
  TUN, DNS, hosts). `providers.yaml` declares providers and optional import
  rules. The provider cache is the native document mihomo downloads. `mio`
  overlays allowed fields from the cache onto the base, installs exactly the
  selected provider, strips its own `x-mio` metadata, and writes an immutable
  generation under the state directory.
- **Prepare.** A missing or unusable provider cache is fetched or repaired by
  an isolated mihomo instance with unique ports, no TUN, and no system DNS
  writes. A working deployment is not touched.
- **Replace.** `start`, `restart`, and `switch` record evidence in
  `pending.json`, launch or replace the owned process, and run readiness and
  proxy checks. State commits only after critical checks pass; otherwise the
  candidate is stopped, DNS is restored, the deployment is left stopped, and
  the error gives the next command. Cleanup failures retain interrupted
  evidence for `doctor` and `stop`.
- **Own.** Before any signal, `mio` verifies the recorded process identity
  (PID, executable, start token, arguments) and refuses to touch an unrelated
  mihomo. On macOS it records the original resolver configuration in `dns.json`
  before changing a network service and restores only that service on stop.
  Linux leaves system DNS untouched.

Two choices are deliberately separate:

- **Selection** is the provider used by the next ordinary start or restart.
  Only `mio provider switch NAME` changes it.
- **Deployment** is the provider and generation `mio` has committed as its
  runtime; it can exist while stopped. `start --provider NAME` (when stopped)
  or `restart --provider NAME` creates a **temporary deployment** for another
  provider without changing the selection; starting a different provider while
  one is already running is a conflict.

There is no live reload: applying a rebuilt runtime always replaces the owned
process. mihomo handles provider downloads and refresh; `mio` has no background
updater and reports cache age as advisory information.

Private state lives under `~/.local/state/mio/` (`state.json`, `pending.json`,
`dns.json`, `mio.lock`, `logs/`, and `generations/`). Config and state use
owner-only permissions; inspection commands redact credentials and values.

### Import rules

A provider contributes nodes by default, as in the quickstart. To copy extra
fields from its cache into the runtime, add `x-mio.import`:

```yaml
    x-mio:
      import:
        hosts:
          mode: merge
          required: true
        dns.nameserver: replace
```

`merge` combines collections while preserving local conflict winners; `replace`
copies the whole field. Optional rules skip a missing path; `required: true`
fails. Use `mio config explain --provider work` to see cache provenance and
rule outcomes without printing values, and `mio config validate --provider work`
to check inputs and assembled structure offline. Full grammar and merge rules
are in [docs/configuration.md](docs/configuration.md#policy-grammar).

## Command map

| Command | What it means |
| --- | --- |
| `mio init [--print]` | Seed missing example config files; preserve existing ones. `--print` writes nothing. |
| `mio config build [--provider NAME] [--output FILE]` | Assemble offline and print a summary. Writes runtime YAML only with `--output` (mode 0600). |
| `mio config validate [--provider NAME]` | Check inputs, policy, cache, imports, and assembled structure offline. |
| `mio config explain [--provider NAME]` | Show cache age, rule outcomes, skips, conflicts, and required failures without values. |
| `mio provider list` / `current` / `show NAME` | Inspect providers, cache, selection, and any different running provider. |
| `mio provider switch NAME` | Prepare, validate, and change the persisted selection. While running, replaces the process only after checks pass. |
| `mio start [--provider NAME]` | Ensure the selected (or temporary) deployment is running and healthy. Same healthy deployment is a no-op; another running provider is a conflict. |
| `mio restart [--provider NAME]` | Build a fresh generation and replace the process (or start it if stopped). Never changes selection. |
| `mio stop` | Universal clean slate: stop verified owned processes discovered from state and generation paths, restore managed DNS, clear interrupted evidence, and prune unreferenced generations. |
| `mio status` | Read-only running/healthy report with provider, generation, checks, warnings, and interrupted state. |
| `mio doctor` | Read-only inspection of binary, paths, permissions, policy, cache, conflicts, interrupted operations, DNS, and TUN. Never repairs. |
| `mio version` | Print the build version without loading configuration. |

For automation, `status`, `doctor`, `provider list/current/show`, and
`config explain` accept `--json`. Exit codes are `0` for success (warnings
allowed), `1` for operational failure, and `2` for usage errors. See
`mio --help` and [docs/SPEC.md](docs/SPEC.md) for the complete contract.

## Platform and scope

- **macOS and Linux only.** macOS manages system DNS through `networksetup`
  when enabled; Linux v1 makes no system DNS writes.
- **Privileges.** TUN runtimes use `sudo` for process operations, trying cached
  or NOPASSWD credentials first and the terminal second. Offline commands,
  `status`, and `doctor` stay unprivileged. Set `tun.enable: false` for an
  unprivileged runtime.
- **Provider activation gates.** Some providers require enabling the
  subscription on their website before their URL serves data (for example
  401/403). `mio` reports that clearly, keeps any warm cache, and lets you
  retry after activating.
- **Upstream home.** Shared with mihomo. `mio doctor` reports root-owned
  directories that block writes; repair them once with
  `sudo chown -R <user>:<group> <path>`.

## Documentation

- [GLOSSARY.md](GLOSSARY.md) — canonical terms: selection, deployment,
  generation, owned process, interrupted state, and more
- [docs/configuration.md](docs/configuration.md) — files, precedence, provider
  examples, import policy grammar, and merge rules
- [docs/lifecycle.md](docs/lifecycle.md) — durable state, activation protocol,
  privileges, health policy, DNS ownership, and interrupted-state cleanup
- [docs/SPEC.md](docs/SPEC.md) — CLI contract, results, and acceptance criteria
- [docs/architecture.md](docs/architecture.md) — package boundaries and
  internal interfaces
- [docs/phase-0-evidence.md](docs/phase-0-evidence.md) — observed mihomo
  behavior behind the design

## Development

```sh
make build    # ./bin/mio with version from git describe
make test     # go test ./...
make vet      # go vet ./...
make check    # test, vet, race tests
```

Tests use fake adapters, temporary directories, and local HTTP servers. Real
TUN and DNS smoke tests belong on isolated machines. Direct `go build`,
`go test`, `go vet`, and `go test -race` work too.
