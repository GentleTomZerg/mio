# Phase 0 external-behavior evidence

[Roadmap](migration.md) · [Go contract](SPEC.md)

Evidence collected on 2026-12-17 using disposable homes, synthetic provider
documents, dedicated loopback ports, and no TUN or system DNS configuration
unless explicitly noted. No private provider URLs, tokens, or controller
secrets appear in this document.

## Environments

| Platform | Version | mihomo | Notes |
| --- | --- | --- | --- |
| macOS | 27.0.1, Darwin 27.0.0 arm64 | Mihomo Meta 1.19.34 darwin arm64 (go1.27.4) | Invoked as uid 501; active user deployment left untouched |
| Linux | Ubuntu 24.04.4 LTS aarch64, kernel 6.8.0 | Mihomo Meta v1.19.34 linux arm64 (go1.26.11) | Isolated Colima VM; privileged TUN tests ran in a separate network namespace |

## Synthetic fixture

A local HTTP server on an ephemeral loopback port provided the provider
document and health endpoint. All tokens below are synthetic.

- Provider document: one `ss` node plus top-level `hosts` and `dns` mappings.
- Required headers: `User-Agent: clash.meta` and a synthetic
  `X-Phase0-Token`; requests missing either returned 403.
- `/work` returned 302 to `/final`; `/final` returned the provider YAML.
- Gated mode returned 403 until `/activate` was requested, simulating a
  provider website switch.
- Slow mode delayed each request by 1.5–2 seconds.
- Config: dedicated `mixed-port`, `external-controller`, `secret`, optional
  loopback `dns.listen`, `proxy-providers.work` with
  `path: ./proxy_providers/work.yaml`, `header` with both required headers,
  and a local `DIRECT` rule for the fixture server.

## Subscription preparation and offline validation

### HTTP provider first load and refresh

**Commands:** `mihomo -d <home> -f <home>/config.yaml`; provider refresh via
`PUT /providers/proxies/work` with the controller secret.

**Observed (macOS and Linux):**

- Exit/process: process remained running; controller answered after 0.018 s
  (Linux) and 0.061 s (macOS); cache file appeared at 0.061–0.074 s.
- Requests: `/work` then `/final`; both carried the configured
  `User-Agent` and `X-Phase0-Token`, including across the redirect.
- Cache path: relative `./proxy_providers/work.yaml` resolved under the `-d`
  home even when the config file lived in a different directory.
- Cache content: the raw provider document was preserved verbatim, including
  top-level `hosts` and `dns` fields.
- Files: non-root cache was owned by the invoking user; modes were 0644 with
  umask 022 on macOS and 0664 with umask 002 in the Linux VM; the
  `proxy_providers` directory was 0755. The upstream home must therefore be
  protected by mio's directory policy if cache privacy is required.
- Provider definition change with the same name and cache path: reload
  returned 204 but the loaded provider kept the old cached nodes; an explicit
  provider refresh returned 204 and loaded the new nodes.
- Provider name change: reload returned 204 and the new provider loaded and
  fetched immediately.

### Provider activation gates

Some providers require the user to visit their official website and enable the
subscription before the URL serves useful data. The fixture simulated this
with a 403 response until `/activate`.

**Observed:**

- Cold start with no cache and a gated URL: controller became ready in
  0.03–0.04 s while the process stayed alive; the provider loaded zero nodes;
  no cache file was created. Logs contained
  `initial proxy provider work error: 403 Forbidden` and
  `[Provider] work pull error: 403 Forbidden`.
- Warm cache start with a gated URL: no provider request was made at startup;
  the cached provider loaded normally and the cache stayed unchanged.
- Refresh while gated: `PUT /providers/proxies/work` returned 503
  `{"message":"403 Forbidden"}`; the existing cache remained byte-identical
  and the old provider nodes stayed loaded.
- Refresh after simulated activation: returned 204; cache and loaded provider
  updated to the new node set.

**Implications for mio:** provider preparation must treat HTTP 401/403 and
similar activation-gate failures as a user-actionable preparation failure,
preserve any existing cache, avoid retry loops, and let the user retry after
enabling the subscription on the provider site. Controller readiness must
never be treated as provider readiness.

### Cold start and one-shot validation

**Commands:** `mihomo -t -d <home> -f <config>` versus launching
`mihomo -d <home> -f <config>`.

**Observed:**

- `-t` with an empty cache: exit 0 in 0.005–0.037 s, zero HTTP requests, no
  cache file or provider directory created. One-shot validation does not
  fetch or prepare a subscription cache.
- Actual startup with an empty cache fetched the provider and wrote the cache.
- With a 1.5 s delay per request (two requests due to redirect), controller
  was ready in ~0.03–0.04 s but cache and loaded provider were not ready
  until ~3.1 s. Readiness must wait for the provider, not just the controller.
- Bounded cleanup: after launching with a 5 s delayed fetch and killing the
  process group at 0.5 s, cleanup took 0.003–0.004 s; no leftover process,
  listeners, or cache file remained; the process ran as uid 501; no TUN
  interface or resolver change occurred; the active macOS user deployment and
  its DNS remained unchanged.

### Offline validation

**Commands:** `mihomo -t -d <home> -f <config>` with empty and warm caches,
with network denied.

**Observed (macOS `sandbox-exec` deny network and Linux `unshare -n`):**

- Empty cache: exit 0, 0 requests, no files created.
- Warm cache: exit 0, 0 requests, no files changed.
- Duration: 0.008–0.03 s on both platforms.
- Offline validation is a pure local check and can stay on the pure path.

## Process ownership and reload

### Ownership observations

**Commands:** detached launch, controller queries, process inspection, and
SIGTERM to an isolated instance.

**Observed (macOS and Linux):**

- Detached launch: the launcher exited while mihomo survived with PPID 1 and
  continued serving the controller.
- Exit detection: after SIGTERM the process exited in 0.004 s, the PID was
  gone, and its listeners were closed.
- Unrelated same-name processes: two isolated mihomo processes with the same
  executable and process name ran side by side; stopping one left the other
  alive; the active macOS user deployment was untouched.
- Observed identity evidence: PID, PPID, UID, launch time (`ps lstart` on
  macOS; `/proc/<pid>/stat` start time on Linux), executable/arguments
  including `-d` and `-f`, and controller endpoint/secret.
- Reload with a changed runtime path kept the same PID, start time, and
  original `-f` arguments while live behavior changed; arguments and PID
  alone cannot prove which generation is loaded.
- PID reuse: in an isolated Linux PID namespace, forcing `ns_last_pid` reused
  PID 2 for a new process whose start time changed from 14976 to 14996. Forced
  reuse was not attempted on the shared macOS host; macOS exposes launch time
  and executable identity, and PID alone is insufficient on both platforms.

### Reload compatibility (mihomo 1.19.34, macOS and Linux)

| Change | Reload result | Live observation |
| --- | --- | --- |
| Provider same name, changed URL, existing cache | 204 | Loaded nodes stayed old until explicit provider refresh returned 204 and updated cache/nodes |
| Provider name change | 204 | New provider loaded and fetched; config references updated |
| DNS listen port | 204 | Old listener closed; new TCP/UDP listener active |
| Mixed port | 204 | Old port closed; new port accepted a proxied request (204) |
| External controller port or secret | 204 | Not applied live; old controller/secret remained active and new endpoint did not listen |
| TUN enable, non-root (macOS and Linux) | 204 | Log reported `configure tun interface: ... not permitted`; no interface appeared; process stayed alive |
| TUN enable/disable, root in Linux network namespace | 204 | `Meta` interface and 198.18.0.0/30 route appeared; disabling removed the interface; `/etc/resolv.conf` unchanged |
| Missing config path | 400 | Old runtime continued serving |
| Invalid YAML config | 400 | Old runtime continued serving |
| Wrong controller secret | 401 | Request rejected; old runtime unaffected |
| Slow provider reload (2 s) with 0.4 s client timeout | Client timed out | Reload actually completed and the provider loaded ~2.1 s later; process stayed alive |

Controller and TUN changes must not be promoted to live-supported without
verification of actual state; a 204 response alone is not proof of
application. A rejected reload never requires a blind restart.

### Scoped elevation and DNS

**Linux (isolated VM, passwordless sudo):**

- `sudo -n true` exited 0; elevated mihomo ran as UID 0 with the sudo parent
  visible.
- A log file opened by the invoking user remained user-owned (tom:tom 0664)
  and captured the child's output.
- The root child created `cache.db` as uid 0 mode 0644 (readable by the
  invoking user); the user-owned config remained user-owned; stopping the
  child through sudo cleaned up.
- Non-root mihomo created cache files owned by the invoking user.
- `/etc/resolv.conf` was unchanged across TUN start/stop; Linux v1 performs no
  system DNS writes.

**macOS (27.0.1, additional checks recorded 2026-12-18):**

- `sudo -n true` exited 1 with `a password is required`; non-interactive
  elevation is unavailable in the agent environment.
- Interactive sudo cancellation: a PTY launched
  `sudo -k -- /usr/bin/touch <disposable-marker>` and sent Ctrl-C, Ctrl-D, or
  closed the PTY at the `Password:` prompt. All three exited 1, printed
  `sudo: a password is required` or `sudo: no password was provided`, left
  the marker absent, and made no file or process changes. No interactive
  authentication success was recorded on this shared host.
- The active user deployment runs as root via `sudo -b`. Its observed identity
  chain was `40858` (`sudo -b`, PPID 1) -> `40859` (`sudo -b`) -> `40860`
  (`mihomo`), all UID 0 with the same launch time and `-d`/`-f` arguments.
  Its `cache.db` was root-owned 0644, `proxy_providers/` root-owned 0755 and
  provider files root-owned 0644, all readable by the invoking user; the
  user-owned `runtime.yaml` remained user-owned. Isolated non-root mihomo
  created user-owned cache files 0644/0755. `mio init` created a 0700 config
  directory and 0600 config files.
- Log capture: a disposable 0700 directory and user-owned 0600 log file were
  opened by the invoking user; redirecting stdout/stderr from the root-setuid
  `/usr/sbin/traceroute -m 1 -q 1 -w 1 127.0.0.1` into that file exited 0 and
  captured output while the file stayed user-owned 0600. A fresh elevated
  mihomo child was not launched because interactive sudo authentication was
  unavailable; the active root mihomo deployment confirms the root cache and
  user-state ownership separation, while inherited-fd capture was verified
  with the root-setuid executable.
- Read-only service discovery works unprivileged
  (`networksetup -listallnetworkservices`, `-getdnsservers`); Wi-Fi has an
  explicit managed resolver (198.18.0.2) and other services are automatic.
- DNS restoration used the inactive `Thunderbolt Bridge` service, leaving the
  active Wi-Fi resolver and its managed mihomo process untouched. On macOS
  27.0.1, `networksetup -setdnsservers` succeeded without `sudo` as the
  logged-in admin-group user (UID 501); both get/set commands exited 0 for a
  valid service and exited 4 with `not a recognized network service` for an
  unknown service.
  - Automatic restoration: original service had no explicit servers;
    `-setdnsservers <service> 198.18.0.53` followed by readback returned
    198.18.0.53; `-setdnsservers <service> Empty` exited 0 and readback
    returned `There aren't any DNS Servers set on Thunderbolt Bridge.`
  - Explicit restoration: setting `203.0.113.10 203.0.113.20` read back in
    order; applying `198.18.0.53` replaced it; restoring
    `203.0.113.10 203.0.113.20` returned the ordered list again.
  - External-change behavior: after applying `198.18.0.53`, an external
    `-setdnsservers` to `192.0.2.53` immediately replaced it on readback, and
    restoring the original required an explicit `Empty` command. Networksetup
    has no compare-and-swap: restoration must read the current value and
    compare it with the recorded applied value before overwriting, preserving
    newer external changes with a warning.
  - Changed files: `/Library/Preferences/SystemConfiguration/preferences.plist`
    was updated by the set commands and its `Thunderbolt Bridge` DNS entry was
    restored to an empty dictionary; Wi-Fi `-getdnsservers` remained
    198.18.0.2, `scutil --dns` resolver #1 remained 198.18.0.2, and the active
    mihomo PID remained unchanged.
  - Limitation: active-service DNS redirection and DHCP/automatic resolver
    behavior were not modified on the shared host; live resolver behavior
    remains an isolated-machine smoke test in the runtime phase.
