# herzi — build plan

herzi is the **inventory controller**: it keeps each InfraEnv's pool of spare machines matched to
HyperShift NodePool demand by calling the workflows `add-server-to-mce` API. The full specification is
[`design/herzi-design.md`](design/herzi-design.md) (Part 1 logic with examples, Part 2 pseudocode, Part 3
flaws and edge cases) with [`design/inventory-controller-original.md`](design/inventory-controller-original.md) retained as historical input.
**The design document is the source of truth; if the code and the design disagree, fix one of them on purpose.**

## Scope of v1
Capacity is add-only: the controller never removes servers because of a surplus, and lowering demand or
the buffer only stops additions. Used servers are retired: an Agent that was ever bound to a tenant cluster is
labelled `redbull.io/claimed` and, once released, removed from the MCE through `remove-server-from-mce`
(design cases 16 and 17). VM creation, orphan-binding detection and install-route idempotency remain backlog items.

```text
buffer = max(minFree, (highPct*demand + 50)/100)  # integer half-up rounding
target = demand + buffer
need   = target - (assigned + claimable + settling + open)
```

With valid observations and an unblocked pool, positive need enters Full/Probe growth.
At or above target, the controller holds (`HoldAtOrAboveTarget = "at or above target"`),
before considering failures or probes. Capacity is never reclaimed because of a surplus: lowering demand or
the buffer only stops additions. Spare capacity can persist indefinitely. Released claimed Agents are
`retiring`, never supply.

With defaults `highPct: 10` and `minFree: 2`:

| Demand | Rounded percentage | Buffer | Target |
|---:|---:|---:|---:|
| 0 | 0 | 2 | 2 |
| 4 | 0 | 2 | 6 |
| 6 | 1 | 2 | 8 |
| 10 | 1 | 2 | 12 |
| 12 | 1 | 2 | 14 |
| 20 | 2 | 2 | 22 |
| 24 | 2 | 2 | 26 |
| 25 | 3 | 3 | 28 |
| 30 | 3 | 3 | 33 |
| 50 | 5 | 5 | 55 |
| 100 | 10 | 10 | 110 |

The default target buffer is now 10%, lower than the former 15% for large pools
and equal to the `minFree` floor for small ones. Demand 20 previously had three spare
machines (target 23); now it has two (target 22), the floor. With integer half-up
rounding, the floor decides the buffer through demand 24; the percentage takes over
at demand 25: `(10*25+50)/100 = 3`. Set `highPct: 15` explicitly to retain the former
target behavior. To raise the buffer, set an explicit `highPct: 30` or increase
`minFree`. Because the controller never removes spare servers, a larger buffer adds
permanent capacity.

Defaults and merged pools cap `highPct` at 1000 and `minFree` at 100000 (both
must be non-negative). Invalid defaults reject the document; invalid merged pool
settings block only that pool with `config_invalid`. Summed eligible demand above
10,000,000 blocks its pool with an `implausible demand` problem. Target and supply
arithmetic is checked even for inputs outside these limits: an unrepresentable
calculation holds with `HoldTargetOutOfRange = "target out of range"` and cannot grow.

Pool IDs are `add-server-to-mce-<mce>_<infraEnv>_<slot>` (slots 1–100); named IDs
are `add-server-to-mce-<mce>_<lowercased-server>`. The first separator is `-`, then `_`
after the MCE and InfraEnv. Exact slot Describes account for pool runs; named runs
are outside pool accounting. The authoritative builders are
`/home/toto/code/workflows/shared/workflow_ids.py`.

Runs started before the workflows PR keep their previous IDs and are not accounted
for by this controller. Start every pool in dry run. Enable real growth
(`dryRunGrow: false`) only after verifying in Temporal that no previous-ID install
runs are still open. There is no automatic multi-family accounting.


## Decisions already made (do not reopen)
- Go, Kubebuilder scaffold, controller-runtime, **no CRD of our own**.
- NodePool / Agent / InfraEnv are read as **unstructured** and parsed into the views in `internal/kube`
  (importing the typed API modules costs >100 modules and an ORM).
- A NodePool selects ONLY by the InfraEnv label; anything else blocks that pool.
- All Agents on the hub are auto-approved. Disk wipe on release happens before an Agent registers.
- Leader election ON. One reconcile per key. Pools reconcile in parallel (`MaxConcurrentReconciles` 4).
- Workflow ids: `add-server-to-mce-<mce>_<infraEnv>_<slot>`; named `add-server-to-mce-<mce>_<lowercased-server>` (see `internal/ids`).
- Probe mode: one machine every 20 min while hardware looks missing.

## Architecture
```
cmd/main.go                    manager, flags, config store, wiring                       (controller WP)
internal/kube/                 views over unstructured InfraEnv/NodePool/Agent            (WP3)
internal/config/               Config, merge, validation, strict load, Store              (WP2)
internal/ids/                  workflow-id builders (DONE, pinned to Python)
internal/pipeline/             PURE stages Attribute/Validate/Decide/Plan + ports          (WP1)
internal/installer/            HTTP client of the add-server-to-mce route                    (WP3)
internal/temporalx/            slot sweep (Describe), failure types, queue pollers         (WP4)
internal/metrics/              Prometheus metrics (names below)                           (controller WP)
internal/controller/           reconciler, watches/mapping, annotations, recheck          (controller WP)
charts/herzi/                  19-file Helm package: metadata, defaults, schema, ignore, templates, rules (WP5)
hack/chart/                    example-values.yaml, monitoring-values.yaml, alerts.test.yaml (WP5)
docs/design/notes/             package implementation decisions and index
Dockerfile, Makefile, .github/, docs/ops, test/crds                                            (WP5)
```

## Work packages and FILE OWNERSHIP
Each agent edits ONLY the paths it owns. Shared contracts already exist and are **read-only** for the
packages: `internal/pipeline/{types,ports,errors,stages}.go`, `internal/kube/types.go`,
`internal/config/types.go`, `internal/ids/*`. If a contract needs to change, STOP and say so in the report.

| WP | Owns | Delivers |
|---|---|---|
| WP1 pipeline | `internal/pipeline/{attribute,validate,decide,plan}.go` and `*_test.go` | the four pure stages; table tests for EVERY row of the design's test table; property tests (rapid); boundary tests |
| WP2 config | `internal/config/*.go` except `types.go`; `internal/config/testdata/` | `Defaults()`, `Load([]byte)` strict YAML with duration strings and unknown-key rejection, `(Config).ForPool/Manages/Validate`, `Store` (atomic last-good snapshot), tests |
| WP3 kube + installer | `internal/kube/*.go` except `types.go`; `internal/kube/testdata/`; `internal/installer/` | parsers `ParseInfraEnv/ParseNodePool/ParseAgent` from `*unstructured.Unstructured`; the HTTP `Installer` with error classification; tests |
| WP4 temporalx | `internal/temporalx/` | `Sweeper` (RunSweeper) and `Queues` (QueueChecker) over `go.temporal.io/sdk/client`; tests with the SDK mocks |
| WP5 ops | `charts/herzi/`, `hack/chart/`, `Dockerfile`, `Makefile`, `.github/`, `.golangci.yml`, `docs/ops/`, `test/crds/`, `README.md` | Helm chart, hardened Deployment, RBAC, ConfigMap sample, alerts, CI, container build, envtest CRD stubs, runbook |
| WP6 controller (phase 2) | `cmd/`, `internal/controller/`, `internal/metrics/` | wiring, reconciler, mapping funcs, recheck, annotations, metrics, envtest suite |

## Rules for every agent
1. Read `docs/design/herzi-design.md` Parts 1-3 first. Record implementation decisions and design references in `docs/design/notes/<package>.md`; follow the Comments policy in `AGENTS.md`.
2. Build and test **only your own packages**: `go build ./internal/<pkg>/... && go test ./internal/<pkg>/...`.
   Never run `./...` (other packages may be mid-edit), never run `go mod tidy`, `go get` or `go mod edit`.
   If you need a module that is not in `go.mod`, do not add it: say so in your report.
3. Standard library `testing` + table tests; `github.com/stretchr/testify` is available; `pgregory.net/rapid` for properties.
   No Ginkgo outside envtest suites.
4. `gofmt`, `go vet` clean. Errors are wrapped with `%w`. No `panic` outside tests. No global mutable state.
   Every external call takes a `context.Context` and honours its deadline. Log with the logr logger passed in.
5. No TODO placeholders in delivered code. If something is unknowable from the repo, record the assumption in `docs/design/notes/<package>.md` and list it in your report.
6. Do NOT commit, do NOT push, do NOT touch git. Do NOT edit files you do not own.
7. Final report: files written, what is tested, what is NOT tested, assumptions, anything that contradicts the design.

## Metrics catalogue (names are a contract; WP5 writes alerts against them, WP6 implements them)
Prefix `herzi_`. Labels: `pool` = InfraEnv name.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `herzi_pool_demand` / `_assigned` / `_claimable` / `_settling` / `_stuck_agents` / `_open_runs` | gauge | pool | the counted terms |
| `herzi_pool_target` / `_need` | gauge | pool | the formula outputs |
| `herzi_pool_blocked` | gauge 0/1 | pool, reason | pool blocked this pass |
| `herzi_pool_probe_mode` | gauge 0/1 | pool | hardware looks missing |
| `herzi_pool_failure_class` | gauge 0/1 | pool, class (`capacity`,`other`,`unknown`) | last failure class |
| `herzi_orders_total` | counter | pool, mode (`full`,`probe`), result (`started`,`short`,`ambiguous`,`rejected`,`dry_run`) | install requests |
| `herzi_machines_ordered_total` | counter | pool | machines requested |
| `herzi_install_errors_total` | counter | pool, kind (`timeout`, `canceled`, `dns_failure`, `connection_refused`, `connection_reset`, `server_closed_connection`, `network_unreachable`, `tls_certificate_not_trusted`, `tls_hostname_mismatch`, `tls_certificate_invalid`, `server_is_not_tls`, `tls_error`, `transport_error`, `rejected_by_api`, `unexpected_http_status`, `invalid_response`, `response_unreadable`, `other`) | failed install requests by cause |
| `herzi_install_http_responses_total` | counter | code (`202`, `422`, ... or `none` when no response arrived) | HTTP status returned by the install endpoint |
| `herzi_install_request_duration_seconds` | histogram | — | time spent in the install POST |
| `herzi_temporal_errors_total` | counter | op (`sweep`, `pollers`), kind (`deadline_exceeded`, `unavailable`, `unauthenticated`, `permission_denied`, `not_found`, `tls_certificate`, `tls`, `canceled`, `grpc_error`, `other`) | failed Temporal reads by cause |
| `herzi_reconcile_duration_seconds` | histogram | — | per reconcile |
| `herzi_sweep_duration_seconds` | histogram | — | per pool sweep |
| `herzi_stuck_after_seconds` | gauge | none | startup-configured open-run alert threshold in seconds (process constant) |
| `herzi_oldest_open_run_seconds` | gauge | pool | for the stuck-run alert |
| `herzi_pollers` | gauge | queue (`activity`,`workflow`,`segment`,`remove`) | poller counts |
| `herzi_pool_retiring` | gauge | pool | released claimed Agents of a managed pool; never supply |
| `herzi_retiring_agents` | gauge | state (`blocked`,`paused`,`dry_run`,`waiting`,`removing`) | released claimed Agents not yet removed, hub-wide |
| `herzi_oldest_retiring_seconds` | gauge | — | age of the oldest `waiting` or `removing` Agent |
| `herzi_agents_labelled_total` / `herzi_label_errors_total` | counter | — | claimed labels written / failed |
| `herzi_removals_total` | counter | result (`started`,`already_running`,`ambiguous`,`rejected`,`dry_run`) | remove-server-from-mce requests; `dry_run` counts Agents entering dry run |
| `herzi_warnings_total` | counter | kind | hub-scoped findings (stray Agent, unattributable NodePool, pool override matching no InfraEnv, ...) |
| `herzi_config_valid` | gauge 0/1 | — | last config update accepted |
| `herzi_last_successful_reconcile_timestamp_seconds` | gauge | pool | liveness of a pool |

## Phases
0. **Bootstrap (done by the lead):** scaffold, contracts, design copy, this plan.
1. **Parallel build:** WP1-WP5 at the same time, disjoint files.
2. **Integration:** WP6 controller wiring against the finished packages, envtest suite.
3. **Review:** Codex + a second reviewer read the whole tree against the design; fixes; `make lint test`.

## Definition of done (production ready)
- `go vet`, `golangci-lint`, `govulncheck` clean; unit coverage of `internal/pipeline` and `internal/config` >= 90%.
- Every invariant and every row of the design's test table is a test.
- envtest suite covers: pool grows, probe mode, blocked pool, paused pool, ignored pool, lease/restart behaviour of the block annotation.
- Container is distroless, non-root, read-only root filesystem, seccomp RuntimeDefault, all capabilities dropped.
- Metrics, probes, RBAC minimal (get/list/watch on the three kinds, get/update/patch on InfraEnv metadata for the block annotation, Lease), leader election with `LeaderElectionReleaseOnCancel`.
- README, runbook and chart alert rules exist; `charts/herzi` passes `make helm-lint helm-test test-alerts manifests-drift`.

## Round 2 safety contracts

The InfraEnv stores `herzi.redbull.io/state` (bounded durable failure/probe evidence) and
`herzi.redbull.io/blocked-until` (pre-POST pending marker). Every attempted POST invalidates its
sweep; the next order requires an observation newer than the previous attempt, including the recheck.
A malformed object blocks only its identifiable pool; unattributed malformed objects warn.
Semantic pool configuration errors publish with other changes and use
`herzi_pool_blocked{reason="config_invalid"}`. Document/hub/default errors retain the last good document.

`maxSlots` must equal 100. Pool limits remain <= 100. Timing relations are
`failureMemory >= 2*probeInterval`, `drawGrace < probeInterval`,
`settlingMax >= probeInterval`, and `interval <= probeInterval` for defaults and every pool.
Acquisition proof uses a completed `acquire_servers` activity, read lazily from run-pinned history.
The alert compares `herzi_oldest_open_run_seconds > ignoring(pool) group_left herzi_stuck_after_seconds`.

The state annotation survives slot reuse and restarts; running recovery proof requires a
post-failure start, age >= drawGrace and completed acquire_servers (or post-failure workflow
completion). Unknown failed history exports class="unknown" and prevents Full spending.
The pending marker is written BEFORE each POST with an independent bounded context;
prewrite failure prevents POST. Definite parsed outcomes clear it with JSON null;
ambiguous/rejected outcomes extend it from outcome time. Failed clear leaves it to expire.

### Configuration migration

Delete `lowPct` and `minBand` from both `defaults` and every pool override, even if
set to zero or null. They are rejected with field-path migration diagnostics, for example:

```text
defaults.lowPct was removed: use highPct as the single target buffer percentage; delete lowPct
pools.<name>.minBand was removed: the controller no longer has a ceiling; delete minBand
```

These are document/schema errors: startup fails, and a reload rejects the entire update,
retaining the last good configuration. Invalid values of supported keys in merged pools
instead publish with `PoolErrors` and block only those pools (`reason="config_invalid"`).
Deploy the migrated config with the new image. Rollback requires the matching old config
as well as the old image; rollout undo alone does not restore ConfigMaps. Choose
`highPct: 15` explicitly for the former target buffer; the new default is 10.
