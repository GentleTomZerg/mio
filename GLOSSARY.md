# mio

mio builds and owns one mihomo runtime for one provider at a time on macOS and Linux.

## Language

### Configuration

**Base**:
The local mihomo settings — listeners, DNS, TUN, groups, rules and hosts — present before any provider fields are imported.
_Avoid_: template, profile, base config

**Provider**:
A named upstream source of proxy definitions that can be selected, prepared and deployed as the only provider in a runtime.
_Avoid_: subscription, subscription profile, config

**Provider cache**:
The native provider document downloaded by mihomo, read by mio as the source for imports.
_Avoid_: subscription file, profile

**Import rule**:
An explicit permission to copy one named field from the provider cache into the base, either merging collections or replacing the local value.
_Avoid_: borrow rule, overlay, patch

**Runtime**:
The complete mihomo configuration for one provider, assembled from the base, the provider cache and its import rules.
_Avoid_: profile, generated config

**Generation**:
An immutable, numbered snapshot of one runtime.
_Avoid_: version, revision

**Upstream home**:
The shared mihomo data directory where provider caches and other upstream files live across deployments.
_Avoid_: data directory, state directory

### Selection and deployment

**Selection**:
The provider chosen for the next ordinary start or restart.
_Avoid_: active provider, running provider, current provider

**Deployment**:
The provider and generation that mio has committed as its runtime, whether its process is running or stopped.
_Avoid_: running provider, live config

**Temporary deployment**:
A running deployment for an explicitly requested provider other than the selection; it leaves the selection unchanged and ends at the next ordinary start, restart or switch.
_Avoid_: temporary selection

**Owned process**:
The one mihomo process that mio launched and can identify by launch evidence, and is therefore allowed to inspect or signal.
_Avoid_: managed process, child process

### Lifecycle

**Provider preparation**:
Obtaining a usable provider cache through an isolated mihomo run without touching the active deployment, TUN or system DNS.
_Avoid_: subscription preparation, bootstrap

**Pending operation**:
Durable evidence that a mutation was interrupted while in progress, recorded before external actions and used only for diagnosis and cleanup, never as executable intent to resume or undo automatically.
_Avoid_: journal, transaction, recovery log

**Interrupted state**:
Evidence of an unfinished mutation, unaccounted live owned process or unresolved ownership that makes ordinary mutations refuse until `doctor` explains it and `stop` cleans it.
_Avoid_: recovery needed, broken state, pending recovery

**Stop cleanup**:
Universal cleanup that stops verified owned processes discovered from state, pending evidence and generation runtime paths, restores managed DNS, clears interrupted evidence and prunes unreferenced generations while keeping selection and the committed deployment.
_Avoid_: recovery, reconciliation, repair

**Managed DNS**:
The system resolver setting of one network service that mio may change during a deployment and must restore on stop.
_Avoid_: system DNS, DNS override

**DNS ownership**:
The recorded original and applied resolver settings that oblige mio to restore managed DNS later.
_Avoid_: DNS backup, DNS state
