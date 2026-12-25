# Mio Go CLI specification

**Approved design · pending implementation.** See the [README](../README.md)
for the current CLI overview and operating guide.

Mio builds a runtime for one provider, controls one owned mihomo process and
checks whether traffic can pass through it. It runs on macOS and Linux, exits
after each command and leaves subscription refresh to mihomo. The Go CLI
replaces the shell command surface without compatibility aliases.

| Reader task | Reference |
| --- | --- |
| Configure a provider or understand a merge | [Configuration](configuration.md) |
| Implement a command or choose an interface | [Architecture](architecture.md) |
| Diagnose activation, DNS or cleanup | [Lifecycle](lifecycle.md) |
| Build, test or migrate a machine | [Migration](migration.md) |
| Revisit the scope of the rewrite | ADR 0002 (historical record, not included in this repository) |

## First use after installation

```sh
mio init
# Edit providers.yaml in the configuration directory.
mio config validate --provider work
mio provider switch work
mio start
mio status
```

Offline validation can report a missing required import on a fresh machine.
In that case run the switch to prepare the cache, then repeat validation.
Switching while stopped leaves the proxy stopped. After editing the base,
inspect adjustments with `mio config explain` and apply them with `mio restart`.

## Command contract

Global options include `--config-dir DIR`, `--verbose` and `--help`. Bare
`mio` prints help without requiring initialized files. Unknown flags, extra
arguments and invalid combinations produce usage errors.

| Command | Observable result |
| --- | --- |
| `init [--print]` | Seed missing files from embedded examples, preserving existing files. Print mode displays examples without writing or reading private values. |
| `provider list` | Show names, selection, deployment and cache age or absence. |
| `provider current` | Show the choice for the next ordinary start and identify any different running provider. |
| `provider show NAME` | Describe type, cache and import policy with credentials redacted. |
| `provider switch NAME` | Prepare and validate one provider. Commit only after successful activation when running. Only this command changes persisted selection. |
| `config build [--provider NAME] [--output FILE]` | Build offline. Report a summary by default. Write secret-bearing YAML only to an explicit private file outside managed generations. |
| `config validate [--provider NAME]` | Check inputs, rules and assembled structure offline. Describe the checks performed. Activation also requires upstream validation. |
| `config explain [--provider NAME]` | Show cache provenance, modes, changes, skips, conflicts and required failures without printing values. |
| `start [--provider NAME]` | Ensure the requested deployment is running and healthy. A temporary provider leaves selection intact. |
| `stop` | Universal clean slate: stop verified owned processes, restore managed DNS, clear interrupted evidence and prune unreferenced generations. |
| `restart [--provider NAME]` | Prepare first, then replace the owned process. Start if stopped. Does not change persisted selection. |
| `status` | Report live identity, provider, generation, uptime, checks, warnings and interrupted state. |
| `doctor` | Inspect binary availability, paths, permissions, policy, cache, conflicts, interrupted operations and DNS ownership without fetching, elevating or repairing. |
| `logs [--follow] [--lines N]` | Read bounded runtime logs. Follow waits for more entries until interrupted. |
| `version` | Print the mio build version without loading configuration. |

### Temporary selection

```sh
mio provider switch work
mio start --provider travel
mio provider current         # work selected, travel running
mio stop
mio start                    # work
```

Mio has no live reload. Applying a rebuilt runtime always replaces the owned
process, so switch, restart and start share one simple path.

An ordinary start against a healthy running process is a no-op. An explicit
different provider on an already running process returns a conflict with a
suggestion to restart or switch. An unhealthy process must be reported.
An ordinary restart resolves the next-start selection; `restart --provider
NAME` replaces the running deployment without changing selection. See
[provider resolution](configuration.md#provider-resolution).

## Results and automation

Inspection commands support `--json` on status, doctor, provider list/current/show
and config explain. Emit one JSON document on stdout even for a completed
unhealthy check. Keep human progress, errors and verbose diagnostics on stderr.
Use stable check identifiers so scripts can ignore presentation wording.

```json
{
  "running": true,
  "healthy": true,
  "selected_provider": "work",
  "deployed_provider": "travel",
  "generation": "0000042",
  "checks": [
    {"name": "proxy", "status": "pass"},
    {"name": "dashboard", "status": "warning"}
  ]
}
```

Exit 0 for success including warnings, 1 for operational failure including
stopped or unhealthy status, 2 for usage errors. A failed switch exits 1 even
when cleanup succeeds. Include the failed step, the provider, whether the
previous deployment is stopped or unchanged, and the next ordinary command.
Exclude URLs carrying tokens, headers, controller secrets, raw configuration
and unfiltered subprocess output from diagnostics.

## Acceptance criteria

- A clean installation with multiple providers never chooses one by YAML order.
- A disconnected machine can build from valid local inputs. Config commands
  leave selection, generations, DNS, process and provider cache unchanged.
- Every runtime contains exactly one provider. No mio metadata reaches mihomo.
- A failed preparation leaves the previous instance serving traffic. Activation
  failure follows [interrupted-state cleanup rules](lifecycle.md#interrupted-state-and-cleanup) and never relaunches the previous deployment.
- A crash cannot silently turn a pending generation into a successful selection.
  After a crash, every live owned process is discoverable from generation
  runtime paths; `doctor` reports interrupted state and `stop` cleans it.
- Required platform evidence and the cutover checklist live in [migration](migration.md).
