# CLAUDE.md

herzi is a Kubernetes controller (Go, controller-runtime, Kubebuilder scaffold, no CRD of its own). On one OpenShift
MCE hub it keeps each InfraEnv's pool of spare machines matched to HyperShift NodePool demand by calling the workflows
`add-server-to-mce` API. Read `docs/design/herzi-design.md` first: it is the source of truth for behaviour.
`AGENTS.md` holds the generic Kubebuilder rules.

## Hard rules

- **Capacity is add-only; used servers are retired.** Target, supply and Hold never remove capacity: there is no ceiling,
  shrink or cooldown, and `lowPct` and `minBand` stay rejected by the config loader. The one removal is retiring: an Agent
  that was ever bound to a tenant cluster is labelled `redbull.io/claimed` and, once released, removed from the MCE
  through the workflows `remove-server-from-mce` route. herzi holds no Kubernetes delete verb; the workflow worker deletes.
- **Fail closed.** Unknown, errored or ambiguous observations block the pool; they are never counted as zero. An unknown
  failure never permits a full order.
- **Never push, open a PR or change a remote** unless the user asks. Commit locally only when asked.
- **Commit and PR text carries only the real description**: no `Co-Authored-By` and no "Generated with" lines.
- **Commits are authored as `TomerKarniol <tomer.karniol@gmail.com>`** (see the global CLAUDE.md); check `git log --format="%an <%ae>" -1` before pushing.
- **Commit subjects are Conventional Commits** (`feat:`, `fix:`, `docs:`, `feat!:`): CI derives the release version and image tag from them.
- **Deploy with the Helm chart only** (`charts/herzi`). No kustomize, no `config/` tree.
- **Read Agent, InfraEnv and NodePool as unstructured** through the views in `internal/kube`. Do not import the typed
  assisted-service or HyperShift API modules (100+ modules and an ORM for a dozen fields).
- **Comments: necessary ones only.** Keep `+kubebuilder` markers, `//nolint` with a reason, one package line, one-line
  contracts, and a short "why" at a safety-critical line. Rationale and decisions belong in `docs/`; moved-out decisions live
  in `docs/design/notes/<package>.md`. No design-section, date, PR or finding-id references in code.
- **Generated files are not edited by hand**: `charts/herzi/files/rbac-rules.yaml` comes from the `+kubebuilder:rbac` markers
  in `internal/controller` via `make manifests`.

## Setup and commands

```bash
export PATH=/home/linuxbrew/.linuxbrew/bin:$HOME/go/bin:$PATH     # go, helm, promtool, kubebuilder
make setup-envtest                                                 # once; then:
export KUBEBUILDER_ASSETS=$PWD/bin/k8s/1.37.0-linux-amd64
```

| Command | What it does |
|---|---|
| `make test` / `make test-integration` | unit tests with the race detector / the envtest suite (real kube-apiserver) |
| `make fmt-check` `make lint` `make vuln` | gofmt check, golangci-lint, govulncheck (all must report nothing) |
| `make manifests` `make manifests-drift` | regenerate / verify the chart's RBAC rules |
| `make helm-lint` `make helm-test` `make helm-package` | strict lint, render assertions, package into `bin/` |
| `make test-alerts` | promtool tests of `charts/herzi/files/alerts.rules.yaml` (cases in `hack/chart/alerts.test.yaml`) |
| `make ci` | lint, vet, test, vuln, chart and alert checks, drift |
| `make deploy VALUES= IMG_REPO= IMG_TAG=` / `make undeploy` | `helm upgrade --install` / `helm uninstall` |

### CI and releases (`.github/workflows/ci.yml`)

- Six parallel jobs: `lint` (`make fmt-check lint`; golangci's `govet` replaces a separate `go vet`), `vuln`, `unit`, `integration`, `chart`, `image`.
  `.github/actions/go` is the shared Go setup with module/build caches. **Every job passes its own `scope`**: jobs sharing one cache key race to save it
  and the loser's compiled output is never stored (an empty `plain` cache cost ~100 s per job once). Tool binaries and envtest assets are cached by pinned version.
- The image is not compiled inside Docker in CI (111 s, no Go cache): `make build` runs on the runner with `GOOS=linux GOARCH=amd64`, and
  `docker build --target prebuilt` copies `bin/manager`. The default Dockerfile target (`runtime`) still compiles in a builder stage for local `make docker-build`.
- Each scope's build cache is keyed by ISO week (`gobuild-<scope>-...-<YYYY-Www>`): it is saved once a week and otherwise only restored, because
  saving ~300 MB at the end of every job sat on the critical path for 5-11 s.
- `publish` (main only, needs all six): version from Conventional Commits (`PaulHatch/semantic-version`), tag, release notes from the subjects,
  image `ghcr.io/team-redbull/herzi:{X.Y.Z,X.Y,X (not 0.x),sha-<7>,latest}` built with plain `docker build --target prebuilt` from the binary the
  `image` job uploaded as an artifact (no second compile, no Buildx). Nothing is tagged or pushed unless every job is green.
- Never cancel a `main` run (`cancel-in-progress` is false there). Every action is pinned to a full commit SHA (copy the pins from `server_scan`).
- After a push to `main`, watch the run (`gh run watch`) and report it; the first run on an empty cache is slow.

### The gate (run all of it after any change; agent reports are not proof)

```bash
gofmt -l cmd internal; go build ./... && go vet ./...
KUBEBUILDER_ASSETS=$PWD/bin/k8s/1.37.0-linux-amd64 go test -race -count=1 -cover ./...
./bin/golangci-lint run ./cmd/... ./internal/...
make vuln helm-lint helm-test test-alerts manifests-drift
```

Unit tests with the fake client passing does not mean envtest passes: run the envtest specs yourself.

## Layout

- `internal/pipeline`: PURE stages `Attribute -> Validate -> Decide -> Plan` plus durable-state merge; no I/O, no clock, no globals.
- `internal/controller`: the pool reconciler, its three watches (all map to the InfraEnv key), the pre-POST block marker,
  metrics wiring; the retirer (`retirer.go`, keyed per Agent) that labels and removes used servers.
- `internal/temporalx`: slot sweep via `DescribeWorkflowExecution` on fixed ids, failure types from the close event, queue pollers.
- `internal/installer`: the single POST to the install route, and the `Remover` POST to the remove route (409 = already
  running); unknown outcomes wrap `ErrAmbiguous`, 4xx wrap `ErrRejected`; never retries.
- `internal/config`: strict loader (durations are strings), per-pool merge and validation, last-good store, file watcher.
- `internal/ids`: workflow ids, pinned to the workflows repo (`shared/workflow_ids.py`): `add-server-to-mce-<mce>_<infraEnv>_<slot>`.
- `internal/metrics`, `internal/kube`, `cmd/main.go`: Prometheus metrics, unstructured views, manager wiring.
- `charts/herzi`: the Helm chart (exactly 21 packaged files; a test asserts the list). Fixtures are in `hack/chart/`.
- `docs/design` (behaviour), `docs/ops` (install, operate, RBAC, runbook), `docs/review` (historical records, do not rewrite).

## Behaviour that must not change without a design decision

- target = demand + max(`minFree`, (`highPct` x demand + 50) / 100), integer half-up; defaults `highPct` 10 (cap 1000), `minFree` 2
  (cap 100000). Supply = assigned + claimable + settling + open runs. An unbound Agent carrying the `redbull.io/claimed`
  key is `retiring` and never supply. `need <= 0` holds before any probe logic.
- Order only against a sweep observed after the previous attempt; the sweeper cache is invalidated after every POST.
- The block marker (`herzi.redbull.io/blocked-until`) is written BEFORE the POST with its own bounded context and cleared after a
  definite outcome; durable pool state lives in `herzi.redbull.io/state`; `herzi.redbull.io/paused` pauses a pool.
- Empty inventory: probe mode orders exactly one machine per `probeInterval` and never stops asking. Recovery proof needs a run
  that started after the last capacity failure and completed an `acquire_servers` activity.
- Pool-scoped problems block only their pool; hub-scoped findings are warnings. `maxSlots` must be 100. Timing relations are
  validated (`failureMemory >= 2*probeInterval`, `interval <= probeInterval`, `settlingMax >= probeInterval`, `drawGrace < probeInterval`).
- Every InfraEnv in `agentNamespace` is managed; `pools` holds overrides only. It is left out of supply and growth (no sweep, orders, pool
  metrics or requeue) when it carries the `ignoreLabel` key (default `herzi.redbull.io/ignore`, any value) or has `pools.<name>.exclude: true`
  (never in `defaults`). Its Agents are still labelled and retired.
- `dryRunGrow` (config, per pool or in `defaults`) logs `Would install` and orders nothing. The code and chart DEFAULT is `true`, so every pool
  starts in dry run. Going live is an explicit `dryRunGrow: false` per pool, one pool at a time. `dryRunRemove` works the same way for
  removals (`Would remove`), also default `true`.
- The retirer labels a bound Agent whatever pause, ignore or dry run say (a missed label cannot be repaired). It removes a released one only
  when every gate holds: no `agentMachineRef`, a `agent-install.openshift.io/bmh` server name (never guessed), no selector that still
  matches it on an Agent-platform NodePool, an AgentMachineTemplate or an AgentMachine with no `agentRef` (CAPI picks with the
  AgentMachine's copy, which can lag the NodePool), pool not paused, remove/activity/segment pollers, no stored rejection
  (`herzi.redbull.io/remove-rejected-until`) in force, no open `uninstall-server-from-hc` run for the server (it waits for this Agent to
  become a free one), no open remove run and `removeRetryAfter` passed since the last one, fewer than `maxOpenRemovals` open, and the
  same answer on an uncached read of the Agent. Dry run stops before the open count and the uncached read.

## Working with Codex agents

Plan and review with Codex, implement with Codex on disjoint files, then verify yourself.

- Start implementers with `--fresh --write`; resuming an earlier read-only thread stays read-only. Pass
  `--model gpt-6.1-sol --effort medium` when the owner asked for it.
- The Codex sandbox cannot bind sockets (no envtest) and may report the Go cache read-only. Tell it:
  `export GOCACHE=/tmp/herzi-go-build GOTMPDIR=/tmp GOFLAGS=-buildvcs=false`, and to stop only if it cannot write under the repo.
- After a partial run, read `git diff HEAD` before relaunching. A forwarder that "failed" may already have started the job
  (`node ~/.claude/plugins/cache/openai-codex/codex/1.0.6/scripts/codex-companion.mjs status`).
- For comment-only refactors prove the code is unchanged: compare each Go file's syntax tree with comments stripped before and after.

## Pitfalls we hit

- A test fake must model reality: a sweeper that never reports the runs an order started makes the controller correctly order
  again. The envtest `world` fake registers open runs on `Install`.
- Test configs must satisfy the validation rules (a requeue interval above `probeInterval` makes the pool `config_invalid`).
- Tool state (`.claude-flow/`, `agentdb.rvf*`, `ruvector.db`) can appear anywhere, including inside the chart; it is git-ignored and
  `.helmignore` keeps it out of a packaged chart. Never commit it.
- Never run `sort -u` on `.gitignore` or other structured files.
- Logs must show the real cause but never credentials: pass external error text through `sanitize`/`summarize` (`internal/controller/logging.go`);
  a failed install is a `pipeline.InstallError` whose `Kind` is also the `kind` label of `herzi_install_errors_total` (keep the label set bounded).
- The install client must not reuse connections (`DisableKeepAlives`): the POST is never retried, so a stale pooled connection would fail it.
- A hub setting is live only if `snapshot()` in the reconciler copies it from the live config; everything else is frozen at startup, so add new live
  settings there and to the docs' list, or the chart's startup checksum must include them.
