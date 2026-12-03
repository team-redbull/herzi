# herzi

Deployment guidance: [Operating guide](docs/ops/operating.md), with defaults in
[values.yaml](charts/herzi/values.yaml) and validation in
[values.schema.json](charts/herzi/values.schema.json).

herzi is the inventory controller for an MCE hub. It keeps each opted-in
InfraEnv's spare machines aligned with HyperShift NodePool demand. NodePools
express worker demand, Agents represent machines, and Temporal install runs
account for machines still on their way.

For each pool, herzi counts assigned, claimable and settling Agents plus open
install runs. It targets demand plus a configurable spare buffer, rechecks live
Kubernetes data before ordering, and calls the workflows add-server-to-mce API in
bounded batches. Missing hardware triggers a one-machine probe every 20 minutes;
uncertain reads and missing workers block growth rather than guessing.

A server that was installed on a tenant cluster never returns to the spare pool: herzi labels every Agent bound to a
cluster `redbull.io/claimed`, stops counting it once it is released, and asks the workflows
remove-server-from-mce API to take it off the MCE.

herzi owns no CRD and watches the operators' InfraEnv, Agent and NodePool resources
as unstructured objects. One elected controller works across pools with bounded
parallelism. Configuration opts pools in, supports per-pool overrides and dry run,
and preserves the last good snapshot when an update cannot be parsed.

## Status

**Add-only capacity, retired used servers:** herzi never removes capacity because of a surplus; lowering demand or the
buffer only stops additions. Its one removal is retiring a released server that was ever bound to a tenant cluster
(the retirer). VM creation, orphan-binding detection and an idempotency key on the install route remain backlog items.

The controller, metrics, manager wiring, generated RBAC and Helm packaging are implemented.
The repository provides unit tests, an envtest integration suite, chart assertions and
promtool alert tests. A live hub rollout, Temporal and workflows connectivity, worker
queues and admission still require the [real-hub checks](docs/ops/operating.md#to-verify-on-a-real-hub).
Every pool starts in dry run: `dryRunGrow` and `dryRunRemove` both default to `true`.

## Architecture

```text
NodePools (demand) ----+
Agents (supply) -------+--> Kubernetes watches / live recheck
InfraEnvs (pool) ------+                  |
ConfigMap ------------+                  v
                               Attribute -> Validate -> Decide -> Plan
                                         ^                 |
Temporal Describe slots + queue pollers --+                 v
                                                 workflows add-server-to-mce
                                                          |
                                                          v
                                                   Temporal -> Agents

Agents (bound) --> retirer: label redbull.io/claimed
Agents (released, labelled) --> retirer gates --> workflows remove-server-from-mce

Lease: one active controller     HTTPS metrics: Prometheus -> alerts -> runbook
```

## Quickstart

Use the Go version in `go.mod` for development, Helm 4.3.1, Python with PyYAML
for chart assertions, and promtool for alert tests. Container builds need Docker or
Podman. Integration tests use envtest's local API server and etcd.

```bash
export PATH=/home/linuxbrew/.linuxbrew/bin:$PATH
make build
make test
make test-integration
make ci  # lint, vet, unit tests, vuln, helm-lint, helm-test, test-alerts, manifests-drift
```

`make ci` excludes integration tests and image builds; CI runs those in separate
jobs (see [CI and releases](#ci-and-releases)). `make helm-test` asserts chart rendering and the exact package contents locally.
`make helm-package` produces the 21-file chart archive in `bin/`: chart metadata,
defaults, schema, `.helmignore`, 15 template/helper files, generated RBAC and native
alert rules. Examples and tests live in `hack/chart/` and are excluded from the package.

### CI and releases

`.github/workflows/ci.yml` runs six jobs in parallel on every pull request and push to `main`: `lint` (gofmt check and
golangci-lint, which includes `go vet`), `vuln`, `unit` (race tests and the coverage gate), `integration` (envtest), `chart`
(Helm and alert checks, RBAC drift) and `image` (builds the static binary and the image, never pushes). Each job has its own
Go build cache (refreshed once a week, so most pushes spend nothing saving it), and the tool binaries and envtest assets are cached
by pinned version, so the first run on an empty cache is slow and later runs are fast. The binary is compiled on the runner so the Go cache applies, and the Dockerfile's `prebuilt`
target only copies it; `make docker-build` still builds everything inside Docker. A superseded branch run is cancelled; a
`main` run never is.

When every job is green on `main`, `publish` computes the next version from the Conventional Commit subjects since the
last `vX.Y.Z` tag (`feat!:` or a `BREAKING CHANGE:` footer is major, `feat:` minor, anything else patch), tags it,
creates a GitHub release whose notes are those subjects, and pushes the image to
`ghcr.io/team-redbull/herzi` as `X.Y.Z`, `X.Y`, `X` (not for 0.x), `sha-<7 chars>` and `latest`. The image is built from the binary the
`image` job compiled in the same run (passed as a one-day artifact), so `publish` neither restores Go nor compiles again. Nothing is
tagged or pushed unless all jobs pass. Deploy a full version, for example `--set image.tag=0.1.1`.

Choose the target hub deliberately, with the external Agent, InfraEnv and NodePool
CRDs already installed. Review [RBAC](docs/ops/rbac.md). Copy the example values,
replace its illustrative endpoints, registry and canonical MCE name (`mceName`), and list pools only to override
settings. Every InfraEnv is managed by default; label one with `herzi.redbull.io/ignore` (or set
`pools.<name>.exclude: true`) to leave it out of supply and growth (its used servers are still retired). Leave
`dryRunGrow` and `dryRunRemove` at their default `true` until you have read the `Would install` and `Would remove` logs. For a private Temporal CA, paste the PEM into `temporal.tls.caCert`; the chart creates the Secret.

```bash
cp hack/chart/example-values.yaml my-hub-values.yaml
# Image: CI publishes ghcr.io/team-redbull/herzi:<version>; to build by hand instead:
# make docker-build docker-push IMG=registry.example.com/herzi:0.1.0 VERSION=0.1.0 COMMIT=unknown
helm template herzi charts/herzi -n herzi-system -f my-hub-values.yaml --set image.tag=0.1.0
helm upgrade --install herzi charts/herzi -n herzi-system --create-namespace \
  -f my-hub-values.yaml --set image.tag=0.1.0
# Equivalent installation, with an explicit image repository:
make deploy VALUES=my-hub-values.yaml IMG_REPO=registry.example.com/herzi IMG_TAG=0.1.0
kubectl -n herzi-system rollout status deployment/herzi
```

Set `image.repository`, `config.mceName`, `config.installURL` and
`config.temporalAddress`; missing required values fail Helm validation before
installation. The chart renders the ConfigMap from `config`. It creates no CRDs
and has no Namespace template. Its only Secrets are the optional CAs from `temporal.tls.caCert` and `installer.tls.caCert`. Helm's `--create-namespace` creates
the release namespace, which uninstall preserves. Never install `test/crds` on
a real hub. See [Install on OpenShift](docs/ops/operating.md#install-on-openshift)
for binary builds, credentials, monitoring, upgrades and uninstall.

For local development, `make run` extracts the example's controller settings into
`/tmp/herzi-dev-config.yaml` and uses the current kubeconfig. Replace the example
endpoints in `hack/chart/example-values.yaml` before running; local execution can order machines.

## Configuration

Helm values put controller settings under `config`; the rendered controller file has hub settings at its YAML top level. Every pool setting lives under `defaults`
and may be overridden under `pools.<InfraEnv name>`. Every InfraEnv in `agentNamespace` is managed
with the defaults; `pools` only holds overrides. Explicit zero/false are overrides; omissions inherit. Durations are strings.
“Required/site-specific” means no portable default is defined by the design or
shared contract. The sample uses illustrative values, not discovered endpoints.

| Setting | Default | Scope | Meaning |
|---|---|---|---|
| interval | 60s | Hub | Normal requeue period |
| reconcileTimeout | 60s | Hub | Overall reconcile deadline |
| mceName | Required/site-specific | Hub | Canonical MCE name, ocp4-... |
| agentNamespace | inventory | Hub | InfraEnv/Agent namespace sent to installer |
| installURL | Required/site-specific | Hub | Full /workflows/server-lifecycle/add-server-to-mce route |
| maxSlots | 100 | Hub | Must equal the API route slot range |
| ambiguousWait | 5m | Hub | Persisted block after an unclear POST |
| stuckAfter | 2h | Hub | Startup open-run warning age; exported as herzi_stuck_after_seconds; restart to change |
| temporalAddress | Required/site-specific | Hub | Temporal host:port (plain gRPC unless Temporal TLS is enabled) |
| temporalNamespace | default | Hub | Temporal namespace |
| activityQueue | server-lifecycle-activity-<mceName> | Hub | Hub activity queue, derived from mceName when not written |
| workflowQueue | add-server-to-mce-workflow | Hub | Install workflow queue |
| segmentQueue | segment-lifecycle-activity | Hub | Segment activity queue |
| highPct | 10 | Pool | Single target buffer percentage, integer half-up rounding |
| minFree | 2 | Pool | Minimum spare buffer; include Replace upgrade surge |
| maxOpenRunsPerPool | 15 | Pool | Concurrent install load cap, at most maxSlots |
| probeInterval | 20m | Pool | Minimum interval between capacity probes |
| drawGrace | 2m | Pool | Minimum age of a post-failure Running run with completed acquire_servers |
| failureMemory | 6h | Pool | Closed failure evidence window |
| settlingMax | 60m | Pool | Unclaimable Agent settling allowance |
| dryRunGrow | true | Pool | Log Would install without posting |
| dryRunRemove | true | Pool | Log Would remove instead of calling remove-server-from-mce; Agents with no pool use `defaults` |
| paused | false | Pool | Observe but never order or remove (used servers are still labelled) |
| defaults | Pool defaults above | Hub structure | Base for every InfraEnv |
| pools | Empty; every InfraEnv uses the defaults | Hub structure | InfraEnv name to pool override mapping; `exclude: true` leaves that InfraEnv out of supply and growth |
| ignoreLabel | herzi.redbull.io/ignore | Hub | An InfraEnv carrying this label key (any value) is left out of supply and growth with its NodePools; its used servers are still retired; live reload |
| removeURL | installURL with its last path segment replaced by remove-server-from-mce | Hub | Full /workflows/server-lifecycle/remove-server-from-mce route; restart to change |
| removeWorkflowQueue | remove-server-from-mce-workflow | Hub | Remove workflow queue; must have pollers before any removal; restart to change |
| maxOpenRemovals | 10 | Hub | Hub-wide cap on running remove runs (1..100); live reload |
| removeRetryAfter | 30m | Hub | Wait after a closed remove run (failed, or completed while the Agent remains) before asking again; at least interval; live reload |

See the [chart values reference](docs/ops/operating.md#chart-values-reference) and
the complete [example values](hack/chart/example-values.yaml), including all Temporal
fields in the shared config contract. TLS paths and API bearer token are supplied
via Secret mounts/environment, not YAML. `maxSlots` must equal 100. Validate
`0 <= highPct <= 1000`, `0 <= minFree <= 100000`, `1 <= maxOpenRunsPerPool <= 100`, positive durations,
`failureMemory >= 2*probeInterval`, `interval <= probeInterval`,
`settlingMax >= probeInterval`, and `drawGrace < probeInterval`, for defaults and merged pools.

A pool can also be paused with `herzi.redbull.io/paused: "true"`.
`herzi.redbull.io/state` stores bounded durable failure/probe evidence;
`herzi.redbull.io/blocked-until` is written BEFORE every POST, cleared with JSON null
after a definite parsed outcome, and extended from outcome time for ambiguous/rejected
outcomes. Failure to prewrite prevents the POST; failed clear leaves expiry protection.
Running recovery proof requires post-failure start, age >= drawGrace, and completed
`acquire_servers`; completion of a post-failure workflow also proves recovery.
Unreadable failed history is `class="unknown"` and prevents Full spending.
See [operations](docs/ops/operating.md) for durable state and strict loading.

Pool IDs are `add-server-to-mce-<mce>_<infraEnv>_<slot>` (slots 1–100); named IDs
are `add-server-to-mce-<mce>_<lowercased-server>`. The first separator is `-`, then `_`
after the MCE and InfraEnv. Exact slot Describes account for pool runs; named runs
are outside pool accounting. The authoritative builders are
`/home/toto/code/workflows/shared/workflow_ids.py`.

Runs started before the workflows PR keep their previous IDs and are not accounted
for by this controller. Pools start in dry run. Enable real growth
(`dryRunGrow: false`) only after verifying in Temporal that no previous-ID install
runs are still open: those started before the 2026-11-01 workflow rename keep `install-server-<mce>_...` ids, which this controller does not count. There is no automatic multi-family accounting.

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
as well as the old image; `helm rollback` restores the previous release values and its rendered ConfigMap. Choose
`highPct: 15` explicitly for the former target buffer; the new default is 10.

## Decision table

From design Part 2, Test table for Decide. Validation runs first: failed reads,
invalid selectors, early-bound/deleting pools, pause, opt-out, active ambiguity
blocks and missing pollers prevent growth. The rows below describe the pure decision
stage after successful validation; supply always includes open runs.

```text
buffer = max(minFree, (highPct*demand + 50)/100)  # integer half-up rounding
target = demand + buffer
need   = target - (assigned + claimable + settling + open)
```

With valid observations and an unblocked pool, positive need enters Full/Probe growth.
At or above target, the controller holds (`HoldAtOrAboveTarget = "at or above target"`),
before considering failures or probes. Capacity is never reclaimed because of a surplus: lowering demand or
the buffer only stops additions, and spare capacity can persist indefinitely. A released Agent labelled
`redbull.io/claimed` is `retiring`, not supply, and is removed from the MCE by the retirer.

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

Each custom-buffer row uses `highPct: 0, minFree: <buffer>`; the demand-50 row
uses defaults (`highPct: 10, minFree: 2`). Probe rows use the default timings.
Validation runs first; ignored or blocked pools never order.

| demand | assigned | claimable | settling | open | recent evidence | buffer | expect |
|---|---|---|---|---|---|---|---|
| 20 | 18 | 3 | 0 | 0 | – | 2 | Grow 1 Full (target 22) |
| 20 | 20 | 2 | 0 | 0 | – | 2 | Hold (at or above target) |
| 20 | 20 | 6 | 0 | 0 | – | 2 | Hold (at or above target) |
| 20 | 18 | 3 | 0 | 1 | – | 2 | Hold (supply 22) |
| 20 | 20 | 6 | 0 | 2 | – | 2 | Hold (supply 28) |
| 20 | 4 | 3 | 16 | 0 | – | 2 | Hold (supply 23) |
| 12 | 4 | 3 | 16 | 0 | – | 2 | Hold (supply 23) |
| 0 | 0 | 0 | 0 | 0 | – | 2 | Grow 2 Full (seed) |
| 0 | 0 | 0 | 0 | 0 | paused | 2 | Blocked (Validate) |
| 6 | 0 | 0 | 0 | 0 | capacity fail 3 min ago, no proof | 2 | Hold "probe wait" |
| 6 | 0 | 0 | 0 | 0 | capacity fail 21 min ago | 2 | Grow 1 Probe |
| 6 | 0 | 0 | 0 | 1 | capacity fail 21 min ago, run started 1 min ago | 2 | Hold "probe running" |
| 6 | 0 | 0 | 0 | 1 | capacity fail 21 min ago, run started 3 min ago, acquire_servers completed | 2 | Grow 7 Full |
| 10 | 4 | 0 | 0 | 6 | capacity fails at 10:00:20; open work started 10:00:00 | 2 | Hold "probe wait" until scheduled probe; older open work does not suppress it |
| 6 | 0 | 1 | 0 | 0 | capacity fail 30 min ago; Completed run started after failure | 2 | Grow 7 Full |
| 6 | 0 | 0 | 0 | 0 | capacity fail 30 min ago; Completed run started before failure | 2 | Grow 1 Probe |
| 6 | 0 | 0 | 0 | 0 | 2 distinct other failures since success | 2 | Grow 8 Full |
| 6 | 0 | 0 | 0 | 0 | 3 distinct other failures since success | 2 | Grow 1 Probe |
| 50 | 0 | 0 | 0 | 0 | – | 5 (default) | Grow 55 Full → Plan one request of 15 |
| 9 | 12 | 0 | 0 | 0 | – | 2 | Hold; sustained assigned > demand alerts |
| 6 | 6 | 1 | 0 | 0 | – | 2 | Grow 1 Full (target − 1) |
| 6 | 6 | 2 | 0 | 0 | – | 2 | Hold (target equality) |
| 6 | 6 | 3 | 0 | 0 | capacity/unknown/three-other failures | 2 | Hold (target + 1); no probe |
| 6 | 6 | 4 | 0 | 0 | – | 2 | Hold (at or above target) |

Additional coverage: zero buffer (`highPct: 0, minFree: 0`); exact-half rounding
(demand 5, `highPct: 10, minFree: 0` gives target 6); and at/above target Holds
for every supply composition, including failure evidence. Under defaults,
demand 20 / assigned 18 / claimable 3 orders 1 toward target 22; even assigned 21
with no other supply needs 1. More supply never increases the order count.


## Metrics

The catalogue below is copied from [PLAN.md](docs/PLAN.md) and implemented in `internal/metrics`.
Prefix `herzi_`. Labels: `pool` = InfraEnv name. Slash abbreviations share the
preceding `herzi_pool_` prefix (for example `_assigned` means `herzi_pool_assigned`).

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `herzi_pool_demand` / `_assigned` / `_claimable` / `_settling` / `_stuck_agents` / `_retiring` / `_open_runs` | gauge | pool | the counted terms (`_retiring` is never supply) |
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
| `herzi_stuck_after_seconds` | gauge | none | Startup stuckAfter threshold in seconds; process constant |
| `herzi_oldest_open_run_seconds` | gauge | pool | for the stuck-run alert |
| `herzi_pollers` | gauge | queue (`activity`,`workflow`,`segment`,`remove`) | poller counts |
| `herzi_retiring_agents` | gauge | state (`blocked`,`paused`,`dry_run`,`waiting`,`removing`) | released claimed Agents not yet removed, hub-wide |
| `herzi_oldest_retiring_seconds` | gauge | — | age of the oldest `waiting` or `removing` Agent |
| `herzi_agents_labelled_total` / `herzi_label_errors_total` | counter | — | claimed labels written / failed |
| `herzi_removals_total` | counter | result (`started`,`already_running`,`ambiguous`,`rejected`,`dry_run`) | remove-server-from-mce requests; `dry_run` counts Agents entering dry run |
| `herzi_warnings_total` | counter | kind | hub-scoped findings (stray Agent, unattributable NodePool, pool override matching no InfraEnv, ...) |
| `herzi_config_valid` | gauge 0/1 | — | last config update accepted |
| `herzi_last_successful_reconcile_timestamp_seconds` | gauge | pool | liveness of a pool |


Alerts use only these names. See [alert rules](charts/herzi/files/alerts.rules.yaml)
and the [runbook](docs/ops/runbook.md). Enable them with `prometheusRule.enabled: true` and verify with `make test-alerts`. Platform scrape-target alerts are also
needed to detect a missing controller before pool series exist.

## Documentation

- [Design, Parts 1–3](docs/design/herzi-design.md)
- [Implementation decision notes](docs/design/notes/README.md)
- [Plan, ownership, metric contract and production definition of done](docs/PLAN.md)
- [Operating guide and real-hub verification](docs/ops/operating.md)
- [Alert runbook](docs/ops/runbook.md)
- [Minimal RBAC and marker review](docs/ops/rbac.md)
- [Packaging validation, assumptions and scaffold changes](docs/ops/packaging.md)
- [Future isolated Kind e2e coverage](test/e2e/README.md)
