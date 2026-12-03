# herzi alert runbook

Implements design Part 2, “Alert by failure type (metrics, not decisions)”,
and Part 3, orphan-bound Agents and stuck runs. Replace pool names with the
alert's `pool` label; the namespace below assumes the shipped example.

Alert rules live in [charts/herzi/files/alerts.rules.yaml](../../charts/herzi/files/alerts.rules.yaml),
with promtool cases in `hack/chart/alerts.test.yaml`. Run `make test-alerts`;
enable the chart resource with `prometheusRule.enabled: true` after installing
Prometheus Operator CRDs and configuring rule discovery.

## Common confirmation commands

```bash
export HERZI_NAMESPACE=herzi-system
export AGENT_NAMESPACE=inventory
export POOL=32-128-zone-1
kubectl -n "$HERZI_NAMESPACE" get deployment herzi
kubectl -n "$HERZI_NAMESPACE" get pods -l app.kubernetes.io/name=herzi -o wide
kubectl -n "$HERZI_NAMESPACE" logs deployment/herzi -c manager --since=1h
kubectl -n "$HERZI_NAMESPACE" get events --sort-by=.lastTimestamp
kubectl -n "$HERZI_NAMESPACE" get leases.coordination.k8s.io -o yaml
kubectl -n "$AGENT_NAMESPACE" get infraenvs.agent-install.openshift.io "$POOL" -o yaml
kubectl -n "$AGENT_NAMESPACE" get agents.agent-install.openshift.io -o yaml
kubectl get nodepools.hypershift.openshift.io -A -o yaml
```

Run each PromQL expression below in the hub Prometheus expression browser (retain
`pool`, `reason` and `queue` labels). To inspect raw metrics with a credential whose
ServiceAccount has the `metrics-reader` ClusterRole:

```bash
kubectl -n herzi-system port-forward service/herzi-metrics 8443:8443
# In another terminal; METRICS_TOKEN is supplied securely, not printed to logs.
kubectl -n herzi-system get secret herzi-metrics-tls -o jsonpath='{.data.ca\.crt}' | base64 -d > /tmp/herzi-metrics-ca.crt
curl --fail --cacert /tmp/herzi-metrics-ca.crt \
  --resolve herzi-metrics.herzi-system.svc:8443:127.0.0.1 \
  -H "Authorization: Bearer $METRICS_TOKEN" \
  https://herzi-metrics.herzi-system.svc:8443/metrics
```

The target TLS certificate must cover `herzi-metrics.herzi-system.svc`. The
Prometheus ServiceAccount needs a binding to `metrics-reader`. Use platform alerts
for missing scrape targets: catalogue gauges alone cannot detect every missing
series, especially before the first reconcile.

<a id="needs-hardware"></a>

## HerziPoolNeedsHardware

Capacity errors (ServerNotAvailableError or ServerReservedError) have kept the pool probing for over 30 minutes.

Confirm with the common kubectl/log commands and these exact PromQL queries:

```promql
herzi_pool_probe_mode == 1 and on(pool) herzi_pool_failure_class{class="capacity"} == 1
herzi_pool_need{pool="32-128-zone-1"}
```

Inspect server-scan availability/reservations for this pool; rack or release matching hardware and allow the next 20-minute probe. A run started after the failure restores Full only if Completed, or Running for at least drawGrace with a completed `acquire_servers` activity in run-pinned history. Runtime alone is not proof. Do not raise the open-run cap to cure missing hardware.

<a id="install-failing"></a>

## HerziInstallFailing

The last failure is outside the capacity class. One failure alerts; three distinct failed execution IDs since the last success can cause probing. Unreadable failed history exports `class="unknown"` and prevents Full spending; inspect Temporal history access even though this alert selects only `class="other"`.

Confirm with the common kubectl/log commands and these exact PromQL queries:

```promql
herzi_pool_failure_class{class="other"} == 1
herzi_pool_failure_class{pool="32-128-zone-1",class="other"}
```

Inspect the latest failed slot close event in Temporal and the install worker logs. Repair boot, discovery, network or ignition failures for the reported error type. Capacity remediation alone will not fix AgentNeverAppearedError or a broken install path.

## Reading the herzi log

At startup herzi says whether it is in dry run (`Dry run is ON by default` / `Dry run is OFF by default`, with the pools that differ), and `Dry run changed` is logged when a reload turns it on or off, for the default or for a single pool.

Logs are JSON. Failures are `level: error` with their own message and the real cause; intended states are `info`.
An error is logged when it first appears or changes and then again every five minutes while it lasts; a hub-wide
problem (Temporal, queues) is logged once, not per pool. Credentials, URL user info and query strings are masked.

`Pool status` (info) is logged when a pool's numbers change and every ten minutes: `demand` is the sum of the
replicas of all its NodePools (listed in `nodePools`), `assigned`/`claimable`/`settling`/`stuckAgents` are its Agents,
`openRuns` are install runs in flight (`oldestOpenRun` is the age of the oldest), `target` is `demand + buffer`,
`shortfall` is `target - (assigned + claimable + settling + openRuns)`, `toOrder` is what herzi will request now
(capped by `maxOpenRunsPerPool` and 20 per request), and `decision` says order, hold or blocked.

| Message (error unless noted) | Metric `kind` / `reason` | Meaning and first check |
|---|---|---|
| `Install request timed out` | `timeout` | The POST took longer than half of `reconcileTimeout` (30 s by default). Machines may have started; the pool waits `ambiguousWait`. Check the API and the route. |
| `... the install URL host name cannot be resolved` | `dns_failure` | The pod cannot resolve the host in `installURL`. Check cluster DNS or use an address that resolves in the cluster. |
| `... refused the connection` / `... was reset` | `connection_refused` / `connection_reset` | Nothing listens, or a firewall/NetworkPolicy/router drops the connection. |
| `... closed the connection without replying` | `server_closed_connection` | The router or a firewall closed the connection before an answer. herzi opens a fresh connection for every POST, so this is not a stale pooled connection. |
| `... is unreachable from this pod` | `network_unreachable` | No route from the pod network to the endpoint. |
| `... TLS certificate is not trusted by this pod` | `tls_certificate_not_trusted` | The install endpoint uses a private CA that the pod does not trust (`curl -k` on a node hides this). Put its CA, PEM, in `installer.tls.caCert`; it is trusted in addition to the system roots. The certificate must also match the host name in `installURL`. |
| `... does not match its host name` / `expired or not valid` | `tls_hostname_mismatch` / `tls_certificate_invalid` | Use the host name in the certificate, or renew the certificate. |
| `... is https but the server does not speak TLS` | `server_is_not_tls` | Use `http://` or fix the route. |
| `Install request got an unexpected HTTP status` | `unexpected_http_status` | Anything other than 200/202/4xx, for example 3xx (redirects are not followed) or 5xx; the log shows `httpStatus` and `responseBody`. |
| `Install request got a reply that is not a valid result list` | `invalid_response` | The body is not the expected `results` JSON, often an HTML login or error page. |
| `Install request rejected by the API` | `rejected_by_api` | A 4xx: nothing started. Read `httpStatus` and `responseBody` (for example a 422 validation message). |
| `Install request accepted` (info) | — | `started`, `alreadyRunning` and `failedSlots` come from the API's per-slot report. |
| `Cannot read the install workflows from Temporal` | `sweep_error` | Temporal is unreachable, the namespace is wrong, or access is denied. The cause is in the error. |
| `Cannot check the Temporal task queues` | `poller_error` | Same, for the queue check. |
| `No worker is polling the Temporal ... queue` | `activity_pollers`, `workflow_pollers`, `segment_pollers` | Temporal answers but no worker listens on the named `queue`. |
| `Cannot read or parse a Kubernetes object` | `read_error` | An Agent, InfraEnv or NodePool could not be read or parsed. |
| `Pool is paused` / `InfraEnv is being deleted` / `... waiting after an uncertain install request` (info) | `paused`, `deleting`, `blocked_until` | Intended states. |

Count failures with `rate(herzi_install_errors_total[15m])` by `kind`, HTTP codes with
`herzi_install_http_responses_total`, and Temporal failures with `herzi_temporal_errors_total` by `op` and `kind`.

<a id="pool-blocked"></a>

## HerziPoolBlocked

Validation has prevented growth continuously for 15 minutes. The reason label identifies the blocker; the alert excludes `reason="paused"` and `reason="blocked_until"`.

Confirm with the common kubectl/log commands and these exact PromQL queries:

```promql
herzi_pool_blocked == 1
herzi_pool_blocked{pool="32-128-zone-1"}
```

```bash
kubectl -n "$AGENT_NAMESPACE" get infraenvs.agent-install.openshift.io "$POOL" -o jsonpath='{.metadata.annotations.herzi\.redbull\.io/blocked-until}{"\n"}'
```

For read/sweep errors restore API or Temporal access and RBAC. For zero pollers repair workers. For selector/config errors correct only the affected pool. For paused states confirm operator intent; to stop herzi touching an InfraEnv entirely label it `herzi.redbull.io/ignore` or set `pools.<name>.exclude: true`; paused pools do not fire this alert. The `herzi.redbull.io/blocked-until` marker is persisted BEFORE every POST, cleared with JSON null after a definite parsed outcome, and extended from outcome time for ambiguous/rejected outcomes. Prewrite failure prevents the POST; failed clear leaves expiry protection. Durable `herzi.redbull.io/state` retains failure/probe evidence across restart and slot reuse. For an ambiguity block let it expire and require a full sweep before ordering; never erase it to force a retry.

<a id="stuck-agents"></a>

## HerziStuckAgents

One or more unbound Agents have remained unclaimable past settlingMax (60 minutes by default).

Confirm with the common kubectl/log commands and these exact PromQL queries:

```promql
herzi_pool_stuck_agents > 0
herzi_pool_stuck_agents{pool="32-128-zone-1"}
```

Inspect status transitions, connectivity, approval and stale agentMachineRef labels. Repair the release/reboot/approval flow. Remove a stale label only after confirming that HyperShift has released the machine. Verify disk wipe before registration; do not force an Agent into claimable state.

<a id="stuck-open-runs"></a>

## HerziStuckOpenRuns

An install slot has been open for more than the startup-configured `stuckAfter` threshold (default 2h), exported as the unlabeled `herzi_stuck_after_seconds` gauge. Changing it requires restarting the controller. This alert alone does not change the decision.

Confirm with the common kubectl/log commands and these exact PromQL queries:

```promql
herzi_oldest_open_run_seconds > ignoring(pool) group_left herzi_stuck_after_seconds
herzi_stuck_after_seconds
herzi_pool_open_runs{pool="32-128-zone-1"}
```

Inspect pending workflow activities and all three worker queues. Repair the failing activity or worker first. Cancel/terminate a workflow only after establishing machine ownership and accounting for cleanup; the controller does not automatically retry a still-open slot.

<a id="no-pollers"></a>

## HerziQueueHasNoPollers

One of the activity, workflow, segment or remove queues has zero pollers. Growth needs activity, workflow and segment; removing used servers needs remove, activity and segment. A queue error also blocks growth, but may surface through the blocked-pool alert instead.

Confirm with the common kubectl/log commands and these exact PromQL queries:

```promql
herzi_pollers == 0
herzi_pollers
```

Check Temporal DescribeTaskQueue credentials, actual task queue names and the corresponding worker deployment. Restore workers and verify positive poller counts before expecting growth. Poller records linger roughly five minutes after worker death.

<a id="not-reconciling"></a>

<a id="controller-down"></a>

## HerziControllerDown

herzi exports no `herzi_config_valid` series for ten minutes: the controller is not running, is crash-looping, or Prometheus cannot scrape it. **Nothing is keeping any pool filled while this fires**, and every other herzi alert is silent because they all compare herzi series that do not exist. Missing series is the only signal in this state, which is why this alert uses `absent()`.

Confirm:

```promql
absent(herzi_config_valid)
up{job=~".*herzi.*"}
```

```bash
kubectl -n herzi-system get deployment herzi
kubectl -n herzi-system get pods -l app.kubernetes.io/name=herzi -o wide
kubectl -n herzi-system describe pod -l app.kubernetes.io/name=herzi | sed -n '/Events:/,$p'
kubectl -n herzi-system logs deployment/herzi -c manager --previous --tail=100
```

The usual causes, in the order to check them:

1. `ContainerCreating` with a `FailedMount` event: the `herzi-config` ConfigMap (or an opted-in TLS Secret) does not exist. The chart renders `herzi-config` from values. Missing `config.mceName`, `config.installURL`, `config.temporalAddress` or `image.repository` fails `helm install` validation early; a missing ConfigMap after installation indicates deletion or an incomplete release.
2. `CrashLoopBackOff` with `The configuration file is invalid` in the log: the log line carries the offending key; fix the site values and run `helm upgrade`.
3. `CrashLoopBackOff` after about two minutes with `Failed to run manager` and a cache-sync error: the controller is **missing RBAC** for Agents, InfraEnvs or NodePools. Check `kubectl auth can-i list agents.agent-install.openshift.io --as=system:serviceaccount:herzi-system:herzi -n inventory` (and the same for `infraenvs` and `nodepools`).
4. A wrong `agentNamespace`: the pod runs but sees no InfraEnvs. The metrics exist in that case, so this alert does not fire; check `herzi_pool_*` for the pools you configured.
5. The pod is healthy but Prometheus cannot scrape it: check the ServiceMonitor, the metrics TLS CA and the `metrics-reader` binding (see operating.md, secure monitoring).

## HerziNotReconciling

A reported pool has had no successful reconcile for ten minutes, sustained for another five minutes. Missing series and a dead scrape target need separate platform monitoring.

Confirm with the common kubectl/log commands and these exact PromQL queries:

```promql
time() - herzi_last_successful_reconcile_timestamp_seconds > 600
herzi_last_successful_reconcile_timestamp_seconds{pool="32-128-zone-1"}
```

Inspect Pod readiness/restarts, lease ownership, errors and external request deadlines. Restore Kubernetes/Temporal connectivity, fix RBAC or recover the controller. Check that the pool is still configured. Do not add replicas to bypass a stuck leader.

<a id="config-invalid"></a>

## HerziConfigInvalid

The latest config update was rejected; this does not imply the invalid values are in use.

Confirm with the common kubectl/log commands and these exact PromQL queries:

```promql
herzi_config_valid == 0
herzi_config_valid
```

```bash
kubectl -n herzi-system get configmap herzi-config -o go-template='{{index .data "config.yaml"}}'
kubectl -n herzi-system logs deployment/herzi -c manager --since=30m
```

Compare the mounted ConfigMap with the intended config; fix unknown keys, duration strings and merged constraints. Upgrade the Helm release with corrected site values and confirm herzi_config_valid returns to 1. Invalid supported settings in a merged pool publish with healthy changes and block only that pool (`reason="config_invalid"`); they do not reject the document. Validate `maxSlots == 100`, `1 <= maxOpenRunsPerPool <= 100`, nonnegative highPct/minFree, positive durations, `failureMemory >= 2*probeInterval`, `interval <= probeInterval`, `settlingMax >= probeInterval`, and `drawGrace < probeInterval`, including defaults and each merged pool.

For migration errors, delete `lowPct` and `minBand` from defaults and every override, including zero/null values. The diagnostics are `defaults.lowPct was removed: use highPct as the single target buffer percentage; delete lowPct` and `pools.<name>.minBand was removed: the controller no longer has a ceiling; delete minBand`. These obsolete keys reject the whole document. Apply the migrated configuration with the new image; rollback requires the matching old configuration. Set `highPct: 15` for the former target buffer, or use the new default 10.

<a id="assigned-exceeds-demand"></a>

## HerziAssignedExceedsDemand

Assigned Agents have exceeded active NodePool demand for three hours, suggesting orphaned bindings. This is an investigation signal, not proof. Free claimable/settling spare capacity alone does not fire this alert: capacity is never reclaimed because of a surplus. Lowering demand or the buffer only stops additions. An orphan-bound Agent stays bound, so the retirer never removes it. Even assigned 21 at demand 20 can still need one addition toward the default target 22.

Confirm with the common kubectl/log commands and these exact PromQL queries:

```promql
herzi_pool_assigned > on(pool) herzi_pool_demand
herzi_pool_assigned{pool="32-128-zone-1"} - on(pool) herzi_pool_demand{pool="32-128-zone-1"}
```

Compare bound clusterDeploymentName references with active NodePools and hosted clusters. Investigate HyperShift release behavior, deleted/paused NodePools and upgrade surge. Repair bindings through the owning operator after confirming ownership. herzi cannot identify or correct orphan bindings automatically.

<a id="retire-blocked"></a>

## HerziRetireBlocked

At least one released used server (an unbound Agent carrying `redbull.io/claimed`) has waited 30 minutes on something a person must fix. It is not supply, so its pool already ordered a replacement; the old machine just stays on the MCE. The controller log names each Agent (`A used server ...`, fields `agent`, `server`, `reason`, `nodePool`).

```promql
herzi_retiring_agents{state="blocked"}
```

```bash
kubectl -n herzi-system logs deployment/herzi -c manager --since=1h | grep -E 'used server'
kubectl -n inventory get agents.agent-install.openshift.io -l redbull.io/claimed -L agent-install.openshift.io/bmh,agentMachineRef
```

By `reason`:

- `unguarded selector`: the `object` in the log still matches the Agent, so CAPI could claim it.
  - `NodePool <ns>/<name>`: add `{key: redbull.io/claimed, operator: DoesNotExist}` to its `agentLabelSelector.matchExpressions` (try a non-production NodePool first; on `upgradeType: Replace` a selector change may roll its nodes), or delete the NodePool if it is unused.
  - `AgentMachineTemplate <ns>/<name>`: HyperShift has not copied the NodePool's new selector yet. Check that the owning NodePool has the expression and is not paused (`spec.pausedUntil`); a template no MachineSet references any more can be deleted.
  - `AgentMachine <ns>/<name>`: it was created before the expression was added and is still waiting for an Agent with the old selector. It clears on its own once it binds another Agent or is deleted; scaling the NodePool down by that machine also clears it. Do not remove the Agent by hand meanwhile.
- `invalid selector`: the named object's `agentLabelSelector` cannot be evaluated, so it could match anything. Fix the selector.
- `agentmachines unknown`: AgentMachines or AgentMachineTemplates could not be listed or parsed; check the herzi ClusterRole (`capi-provider.agent-install.openshift.io` get/list/watch) and the object in the log.
- `no bmh label`: herzi will not guess a server name. Find the server from the Agent's BareMetalHost or inventory and run remove-server-from-mce for it by hand through the workflows UI or API; never use the Agent name, which is a UUID.
- `held by an AgentMachine`: CAPI has not finished releasing it. Check the AgentMachine named by the `agentMachineRef` label; remove a stale label only after confirming HyperShift released the machine.
- `no workers`: the remove workflow, activity or segment queue has no pollers; see [HerziQueueHasNoPollers](#no-pollers).
- `rejected by the API`: the route refused the request (HTTP 4xx); the log carries the response body. herzi stores the retry time in the Agent's `herzi.redbull.io/remove-rejected-until` annotation and retries after it, also across restarts. Delete the annotation to retry sooner once the cause is fixed.
- `unreadable rejection time`: that annotation is not an RFC 3339 time; delete it.
- `pool unknown` or `nodepools unknown`: an InfraEnv or NodePool could not be read or parsed; check RBAC and the object named in the log.

<a id="retirement-slow"></a>

## HerziRetirementSlow

A used server has been waiting (`waiting` or `removing`) for over two hours. Either its remove-server-from-mce run keeps failing or never finishes, Temporal Describe keeps failing, or `maxOpenRemovals` runs are all stuck.

```promql
herzi_oldest_retiring_seconds
herzi_retiring_agents
herzi_removals_total
```

A retiring Agent also waits (reason `uninstall running`) while an `uninstall-server-from-hc-<server>` run is open, which can take about an hour with a slow drain.

Open the run `remove-server-from-mce-<server>` in Temporal. `BmhDeletionTimeoutError` means metal3 did not let the deleted BareMetalHost go within 15 minutes (its message carries metal3's state; usually an unreachable BMC); `HostPowerOffTimeoutError` is the same for runs started before the workflows change of 2026-11-24; `ServerStillPresentError` means something re-created the host; a Running run with repeated schedule-to-start timeouts means no worker on the MCE activity queue. herzi asks again `removeRetryAfter` after a run closes; a run completing with `found: false` while the Agent remains means the bmh label does not name this server.

