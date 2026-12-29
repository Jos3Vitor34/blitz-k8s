# `blitz-k8s` Technical Specification

## 1. Overview & Objectives

`blitz-k8s` (`github.com/Jos3Vitor34/blitz-k8s`) is a lean, zero-cost, cloud-native system designed to demonstrate production-grade **concurrent Go**, **Kubernetes (K8s)** operations, **Horizontal Pod Autoscaling (HPA v2)**, **Canary Deployments (90/10)**, and **Prometheus observability**.

- **Domain:** An NFL season and playoff Monte Carlo simulation engine driven by Elo ratings and controlled variance (Upset / "Zebra" Factor), paired with a concurrent CLI load generator to validate autoscaling and live traffic splitting.
- **Zero External State:** All 32 NFL teams and baseline Elo ratings are embedded directly into the Go binary via `//go:embed` (`data/teams.json`). No database, cache, or writable filesystem is required.

---

## 2. Repository Layout

```text
blitz-k8s/
├── .github/
│   ├── dependabot.yml                  # Weekly Go module and GitHub Actions updates
│   └── workflows/
│       ├── ci.yaml                     # Lint, race tests, Helm checks, image size gate, Kind smoke test
│       ├── release.yaml                # On a v* tag: multi-arch images to GHCR + GitHub Release
│       └── security.yaml               # govulncheck and CodeQL (pull requests, main, weekly)
├── cmd/
│   ├── server/                         # blitz-engine HTTP API entrypoint
│   └── loadgen/                        # blitz-loadgen concurrent CLI entrypoint
├── data/
│   └── teams.json                      # 32 NFL teams with conference, division, and Elo ratings
├── deploy/
│   ├── helm/
│   │   └── blitz-engine/               # Helm v3 chart (Deployments, Service, HPA, PDB, NetPol, ServiceMonitor)
│   │       ├── dashboards/             # Grafana dashboard JSON (section 8.4)
│   │       └── templates/
│   └── kind/
│       ├── cluster-config.yaml         # Local multi-node Kind cluster configuration
│       ├── metrics-server/             # metrics-server kustomization (+ --kubelet-insecure-tls)
│       └── monitoring/                 # kube-prometheus-stack values for the local cluster
├── docs/
│   ├── development.md                  # Running from source, tests, cluster, chart and releases
│   ├── live-checks.md                  # Raw output of the live checks
│   └── images/                         # Images used by the READMEs
├── hack/
│   ├── lib.sh                          # Shared helpers for the cluster scripts
│   ├── test.sh                         # Race tests and the coverage gate (section 9)
│   ├── kind-up.sh                      # Creates the Kind cluster and installs metrics-server
│   ├── smoke.sh                        # In-cluster HTTP smoke test (section 9)
│   ├── load.sh                         # Runs blitz-loadgen inside the cluster
│   ├── verify-hpa.sh                   # Live HPA scale-out / scale-down check (acceptance 6)
│   ├── verify-canary.sh                # Live 90/10 canary split check (acceptance 7)
│   ├── verify-monitoring.sh            # Live Prometheus and Grafana check (acceptance 9)
│   └── test-helm.sh                    # Helm chart render tests (section 8.3)
├── internal/
│   ├── httpapi/                        # HTTP handlers, middleware, request validation, JSON contracts
│   ├── simulator/                      # Concurrent Monte Carlo worker pool & Elo simulation engine
│   └── telemetry/                      # Isolated Prometheus registry, collectors, and metric definitions
├── CHANGELOG.md                        # Release notes (Keep a Changelog); the release workflow reads it
├── CLAUDE.md                           # Architecture & engineering rules for AI-assisted implementation
├── Dockerfile                          # Multi-stage static Go build -> Distroless non-root (< 15 MB)
├── LICENSE                             # MIT
├── Makefile                            # Build, test, benchmark, Docker, Kind, Helm, and load test automation
├── README.md                           # International showcase documentation (English)
├── README.pt-BR.md                     # Brazilian Portuguese showcase documentation (PT-BR)
├── SECURITY.md                         # Vulnerability reporting, scope and security practices
├── SPEC.md                             # This technical specification
├── go.mod
└── go.sum
```

---

## 3. Domain Model & Simulation Engine (`internal/simulator`)

### 3.1 Embedded Dataset (`data/teams.json`)
- Contains all **32 NFL teams** across 2 conferences (`AFC`, `NFC`) and 4 divisions per conference (`North`, `South`, `East`, `West`), 4 teams per division.
- Schema per team:
  ```json
  {
    "id": "KC",
    "name": "Kansas City Chiefs",
    "conference": "AFC",
    "division": "West",
    "elo": 1685
  }
  ```
- Embedded via `//go:embed` and decoded once at startup into an immutable slice/array (`[32]Team`).

### 3.2 Elo Probability & Upset Variance ("Zebra Factor")
- Standard Elo win probability for Team A vs. Team B:
  $$P(A \text{ beats } B) = \frac{1}{1 + 10^{(R_B - R_A)/400}}$$
- Controlled variance (`upset_factor`, float64 in `[0.0, 1.0]`, default `0.15`):
  - Scales Gaussian/uniform noise injected into effective team strength during regular-season standings resolution and single-game playoff matchups, modeling real-world NFL parity ("Any Given Sunday").
  - `upset_factor = 0.0` yields pure Elo determinism plus base match probability; higher values flatten win probabilities toward parity.

### 3.3 Monte Carlo Iteration Model
Each iteration simulates a full NFL season outcome:
1. **Regular Season Resolution:** Perturbs each team's effective season Elo using `upset_factor` and resolves conference rankings to crown the **4 division winners** (seeds 1–4) and **3 wild-card teams** (seeds 5–7) per conference (`AFC` and `NFC`).
2. **Playoff Bracket (14 teams):**
   - **Wild Card Round:** Seed 2 vs 7, Seed 3 vs 6, Seed 4 vs 5 (Seed 1 receives a bye).
   - **Divisional Round:** Re-seeded — Seed 1 plays lowest remaining seed; remaining two winners play each other.
   - **Conference Championships:** AFC Champion and NFC Champion decided via Elo matchup.
   - **Super Bowl:** AFC Champion vs NFC Champion decided via Elo matchup.
3. **Aggregation:** Tallies per-team counts for `playoff_appearances`, `division_wins`, `conference_wins`, and `super_bowl_wins`.

### 3.4 Concurrency & Hot-Path Performance Requirements
- **Worker Pool:** Splits `N` simulations into fixed chunks of 256 iterations (the last one may be shorter) and spreads the chunks evenly across `W` workers (`W = runtime.GOMAXPROCS(0)` by default, overridable via `SIM_WORKERS`). `W` never exceeds the number of chunks, so the reported `workers` counts only goroutines that had work.
- **PRNG:** Uses `math/rand/v2` with a dedicated `*rand.Rand` (`rand.NewPCG(s1, s2)`) **per worker** — never sharing a global locked PRNG. The worker reseeds its generator at the start of every chunk from the run seed and the **chunk index**, never from the worker index.
- **Reproducibility:** The same non-zero `seed`, `simulations` and `upset_factor` give identical `results` for any worker count, so a laptop and a CPU-limited pod agree.
- **Zero Allocations in Hot Path:** Each worker pre-allocates fixed-size stack/local arrays (e.g., `[32]int`, `[32]float64`, `[4]int`, `[7]int`) and local tally arrays (`[32]teamTally`). Worker tallies are merged once after all workers finish. Benchmarks must confirm `0 allocs/op` per single simulation iteration.
- **Cancellation:** Workers check `ctx.Err()` before every chunk (every 256 iterations) and abort immediately when the request context is canceled or times out.

---

## 4. HTTP API Server (`cmd/server` & `internal/httpapi`)

### 4.1 Runtime Configuration (Environment Variables)
| Variable | Default | Description |
| :--- | :--- | :--- |
| `PORT` | `8080` | TCP port for the HTTP server |
| `APP_VERSION` | `v1-stable` | Release identifier propagated in `X-App-Version` header and Prometheus labels |
| `LOG_LEVEL` | `info` | Structured JSON log level (`debug`, `info`, `warn`, `error`) |
| `SIM_WORKERS` | `0` | Worker pool size (`0` uses `runtime.GOMAXPROCS(0)`) |

### 4.2 Global HTTP Behavior
- Uses Go 1.23+ standard library `net/http` with Go 1.22+ `ServeMux` method/path patterns (`POST /api/v1/simulate`, `GET /healthz`, `GET /readyz`, `GET /metrics`).
- Every HTTP response sets `X-App-Version: <APP_VERSION>`.
- Server timeouts: `ReadHeaderTimeout: 5s`, `ReadTimeout: 10s`, `WriteTimeout: 30s`, `IdleTimeout: 60s`.
- Request body limit: `1 MiB` (`http.MaxBytesReader`).

### 4.3 Endpoints

#### `POST /api/v1/simulate`
Runs `N` Monte Carlo NFL season simulations and returns aggregated team probabilities.

- **Request Body (`application/json`, optional/empty allowed):**
  ```json
  {
    "simulations": 10000,
    "upset_factor": 0.15,
    "chaos_ms": 0,
    "seed": 0
  }
  ```
- **Validation Rules:**
  - `simulations`: integer, default `10000`, valid range `[1, 250000]`.
  - `upset_factor`: float64, default `0.15`, valid range `[0.0, 1.0]`.
  - `chaos_ms`: integer, default `0`, valid range `[0, 5000]`. If `> 0`, performs a context-aware sleep of `chaos_ms` milliseconds before/after simulation to test latency alerts, timeouts, and HPA behavior.
  - `seed`: uint64, default `0` (non-deterministic entropy when `0`; reproducible `results` when `> 0`, whatever the worker count: see section 3.4).
  - Unknown JSON fields are rejected (`dec.DisallowUnknownFields()`).
- **Success Response (`200 OK`):**
  ```json
  {
    "app_version": "v1-stable",
    "simulations": 10000,
    "upset_factor": 0.15,
    "duration_ms": 12.45,
    "workers": 4,
    "results": [
      {
        "team_id": "KC",
        "name": "Kansas City Chiefs",
        "conference": "AFC",
        "division": "West",
        "elo": 1685,
        "playoff_pct": 91.42,
        "division_win_pct": 68.10,
        "conference_win_pct": 28.45,
        "super_bowl_win_pct": 16.80
      }
    ]
  }
  ```
  `results` contains all 32 teams sorted descending by `super_bowl_win_pct`, then `playoff_pct`, then `team_id`.
- **Error Response (`400 Bad Request` / `503 Service Unavailable`):**
  ```json
  {
    "error": {
      "code": "INVALID_ARGUMENT",
      "message": "simulations must be between 1 and 250000"
    }
  }
  ```

#### `GET /healthz` (Liveness Probe)
- Always returns `200 OK` while the process is healthy:
  ```json
  {"status": "ok", "version": "v1-stable"}
  ```

#### `GET /readyz` (Readiness Probe)
- Returns `200 OK` during normal operation:
  ```json
  {"status": "ready", "version": "v1-stable"}
  ```
- Immediately switches (via `atomic.Bool`) to `503 Service Unavailable` when `SIGTERM` or `SIGINT` is received:
  ```json
  {"status": "draining", "version": "v1-stable"}
  ```

#### `GET /metrics` (Prometheus Scrape Endpoint)
- Exposes Prometheus text exposition format using an isolated `prometheus.Registry` (`promhttp.HandlerFor`).

### 4.4 Graceful Shutdown Sequence
On `SIGTERM` or `SIGINT`:
1. Set readiness flag to `false` (`/readyz` immediately returns `503`).
2. Log shutdown initiation (`slog.Info`).
3. Wait **3 seconds** (`drainDelay = 3 * time.Second`) to allow Kubernetes EndpointSlice propagation and kube-proxy iptables/IPVS updates so no new traffic is routed to the terminating pod.
4. Invoke `server.Shutdown(ctx)` with a **15-second** timeout (`shutdownTimeout = 15 * time.Second`) to let in-flight simulations complete.
5. Exit cleanly (`0`) or log error on forced shutdown.

The sequence lives in `serve(ctx, logger, srv, ln, ready, shutdownTimings)` in `cmd/server`; `run` passes the production delays, and `cmd/server/main_test.go` drives it with short delays over a real loopback listener and the real API handler. The tests require that readiness flips within 100 ms of the signal, that the server keeps accepting new connections (answering `/readyz` with `503`) during the drain delay and does not return before it, that a `chaos_ms` request in flight when `Shutdown` starts completes with `200`, and that a request outlasting the shutdown timeout makes `serve` return an error wrapping `context.DeadlineExceeded`.

---

## 5. Observability & Telemetry (`internal/telemetry`)

- Uses a dedicated `prometheus.NewRegistry()` (never the global `DefaultRegisterer`).
- Registers `collectors.NewGoCollector()` and `collectors.NewProcessCollector(collectors.ProcessCollectorOpts{})`.
- Custom application metrics:
  - `blitz_http_requests_total` (`CounterVec`): labels `method`, `route`, `status`, `app_version`.
  - `blitz_http_request_duration_seconds` (`HistogramVec`): labels `method`, `route`, `app_version`. Buckets: `[0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5]`.
  - `blitz_simulations_total` (`CounterVec`): labels `app_version`. Incremented by the number of Monte Carlo iterations completed.
  - `blitz_simulations_inflight` (`Gauge`): current number of concurrent `/api/v1/simulate` executions.
- Structured JSON logging via standard library `log/slog`.

---

## 6. Load Generator CLI (`cmd/loadgen` — `blitz-loadgen`)

### 6.1 Flags
| Flag | Default | Description |
| :--- | :--- | :--- |
| `--url` | `http://localhost:8080/api/v1/simulate` | Target simulation endpoint |
| `--rps` | `50` | Target requests per second (constant rate) |
| `--duration` | `30s` | Total test duration |
| `--concurrency` | `16` | Number of concurrent worker goroutines |
| `--simulations` | `10000` | `simulations` value sent in each request payload |
| `--upset-factor` | `0.15` | `upset_factor` value sent in each request payload |
| `--chaos-ms` | `0` | `chaos_ms` value sent in each request payload |
| `--timeout` | `10s` | Per-request HTTP timeout |
| `--keepalive` | `true` | Reuse TCP connections across requests; `--keepalive=false` opens one connection per request |

### 6.2 Architecture & Output
- Rate pacing via `golang.org/x/time/rate.NewLimiter(rate.Limit(rps), max(1, concurrency))`.
- Shared `http.Client` with tuned `http.Transport` (`MaxIdleConns`, `MaxIdleConnsPerHost`, `IdleConnTimeout`) for connection reuse.
- Collects latency samples, status code distribution, transport errors, and `X-App-Version` response header distribution.
- Prints a consolidated terminal report at completion:
  - Total requests, duration, achieved RPS
  - Success count/rate (`2xx`) and error count/rate (`4xx`/`5xx`/transport)
  - Latency percentiles: `min`, `p50`, `p95`, `p99`, `max`
  - Traffic split by `X-App-Version` (e.g., `v1-stable: 90.2%`, `v2-canary: 9.8%`)
- Measurement semantics:
  - Latency is measured from request start until the response body is fully drained, for every HTTP response (any status). Transport errors carry no latency sample.
  - Pacing stops when `--duration` elapses; requests already in flight complete (bounded by `--timeout`). Requests aborted by `SIGINT`/`SIGTERM` are excluded from the report.
  - Redirects are not followed; `3xx` responses are reported as errors.
- Exit codes: `0` when at least one request returned `2xx`, `1` when none did, `2` on invalid flags.
- The report header shows `Keep-alive on|off`.
- Note: kube-proxy balances per TCP connection, and by default `blitz-loadgen` reuses keep-alive connections (one per worker), so the canary share reflects where those few connections landed. Measure the canary split with `--keepalive=false` (every request picks an endpoint), and target the `Service` from inside the cluster (`kubectl port-forward` pins every connection to a single pod).

---

## 7. Containerization (`Dockerfile`)

- **Builder stage:** `golang:${GO_VERSION}-alpine` (default `GO_VERSION=1.27.5`, the same patch release as the `go` directive in `go.mod`), `CGO_ENABLED=0 GOOS=linux`, compiled with `-trimpath -ldflags="-s -w"`.
  - `GO_VERSION` must satisfy the `go` directive in `go.mod`: official Go images set `GOTOOLCHAIN=local`, and the pinned dependencies (`prometheus/client_golang` v1.25, `golang.org/x/*`) require Go >= 1.26, so a `golang:1.23-alpine` builder cannot compile the module.
- **Runtime stage:** `gcr.io/distroless/static-debian12:nonroot`.
- **Pinned bases:** both base images are pinned by multi-arch index digest (`GOLANG_DIGEST`, `DISTROLESS_DIGEST` build args), so a rebuilt upstream tag cannot change the build or the size gate in an unrelated change. Bumping `GO_VERSION` requires updating `GOLANG_DIGEST` in the same change (passing `GO_VERSION` alone is ignored by the pinned digest): `docker buildx imagetools inspect golang:<version>-alpine` (and `docker buildx imagetools inspect gcr.io/distroless/static-debian12:nonroot` for `DISTROLESS_DIGEST`).
- Runs as non-root user (`UID 65532`), read-only filesystem compatible, exposes port `8080`.
- Target final image size: **< 15 MB** (15,000,000 bytes), measured as the sum of the uncompressed layer sizes (`docker history`). `docker image inspect .Size` is not used: with the containerd image store it also counts the compressed blobs kept on disk.
- **Loadgen stage (`docker build --target loadgen`):** `blitz-loadgen` on the same distroless base, `UID 65532`, entrypoint `/blitz-loadgen`. It is declared before the engine stage, so a plain `docker build` still produces the engine image.

---

## 8. Kubernetes, Kind & Helm Chart (`deploy/`)

### 8.1 Local Kind Cluster (`deploy/kind/cluster-config.yaml`)
- Multi-node cluster: **1 `control-plane` + 2 `worker` nodes**, all on `kindest/node:v1.37.0` pinned by digest (the kind v0.33.0 default).
- Cluster name `blitz` (kubectl context `kind-blitz`); the release runs in namespace `blitz`. Every cluster target passes the context explicitly instead of using the current one.
- `metrics-server` v0.9.2 deployed from `deploy/kind/metrics-server` (upstream release manifest + `--kubelet-insecure-tls` patch via kustomize), so `kubectl top pods` and HPA v2 function reliably in Kind and re-applying it is a no-op.
- Images reach the nodes with `kind load docker-image`; Kind deploys set `image.repository=$(IMAGE)`, `image.tag=$(TAG)` and `image.pullPolicy=Never` (a missing image fails fast instead of trying a registry), plus a `blitz-engine/image-id` pod annotation holding the local image ID, so rebuilding an image under the same tag rolls the pods.

### 8.2 Helm Chart v3 (`deploy/helm/blitz-engine`)
- Chart `apiVersion: v2` (installs with Helm 3 and Helm 4), `kubeVersion: >=1.23.0-0`.
- **Selector labels:** every resource selects on `app: blitz-engine`, `app.kubernetes.io/name: blitz-engine`, and `app.kubernetes.io/instance: <release>`, so two releases in one namespace never route to each other's pods.
- **Service:** `ClusterIP` on port `80` (port name `http`) targeting container port `8080`, selecting the shared selector labels without a `version` label (spans stable and canary pods).
- **Deployments** (named `<fullname>-stable` / `<fullname>-canary`; `blitz-engine-stable` / `blitz-engine-canary` for release `blitz-engine`):
  - `blitz-engine-stable`: `APP_VERSION=v1-stable`. In HPA mode `spec.replicas` is omitted so the HPA owns the count (starts at `1`); `replicas: 9` in Canary 90/10 mode; `stable.replicas` (`1`) when both modes are off.
  - `blitz-engine-canary`: rendered when `canary.enabled=true`, `APP_VERSION=v2-canary`, `replicas: 1`, image tag `canary.imageTag` (defaults to `image.tag`).
  - Both share label `app: blitz-engine` plus version label `version: stable` / `version: canary`. Each Deployment's selector includes its `version` label so the two ReplicaSets never overlap.
  - `terminationGracePeriodSeconds: 30` (covers the 3s readiness drain plus the 15s shutdown timeout) and `automountServiceAccountToken: false` (the app never calls the Kubernetes API).
- **Mode values:** `autoscaling.enabled` (default `true`), `canary.enabled` (default `false`). Canary mode always wins: with `canary.enabled=true` the HPA is not rendered, whatever `autoscaling.enabled` says.
- **SecurityContext (Pod & Container):**
  - `runAsNonRoot: true`
  - `runAsUser: 65532`
  - `readOnlyRootFilesystem: true`
  - `allowPrivilegeEscalation: false`
  - `capabilities.drop: ["ALL"]`
  - `seccompProfile.type: RuntimeDefault`
- **Resources:**
  - `requests`: `cpu: 100m`, `memory: 64Mi`
  - `limits`: `cpu: 500m`, `memory: 128Mi`
- **Probes:**
  - `livenessProbe`: `HTTP GET /healthz:8080` (`periodSeconds: 10`, `failureThreshold: 3`)
  - `readinessProbe`: `HTTP GET /readyz:8080` (`periodSeconds: 5`, `failureThreshold: 1`)
- **HPA v2 (`autoscaling/v2`):**
  - Targets `blitz-engine-stable` (enabled when `autoscaling.enabled=true` and `canary.enabled=false`).
  - `minReplicas: 1`, `maxReplicas: 5`, target average CPU utilization `60%`.
  - `behavior.scaleUp`: `stabilizationWindowSeconds: 0`, policy max `2` pods per `15` seconds.
  - `behavior.scaleDown`: `stabilizationWindowSeconds: 60`.
- **PodDisruptionBudget (`policy/v1`):** `minAvailable: 1`, selecting `app: blitz-engine` (both tracks). Toggle: `podDisruptionBudget.enabled` (default `true`).
- **NetworkPolicy (`networking.k8s.io/v1`):** toggle `networkPolicy.enabled` (default `true`).
  - Default-deny ingress and egress for `app: blitz-engine` (`policyTypes: [Ingress, Egress]`).
  - Explicit ingress allow on TCP `8080` from any source for application traffic and Prometheus scraping.
  - Zero egress required (fully self-contained binary): `egress: []`.
- **ServiceMonitor (`monitoring.coreos.com/v1`):** Optional (`serviceMonitor.enabled: false` by default), scrapes `/metrics` on port `http` every `serviceMonitor.interval` (`15s`); `serviceMonitor.labels` adds labels for the Prometheus selector.
- **Grafana dashboard:** Optional (`grafanaDashboard.enabled: false` by default). A `ConfigMap` named `<fullname>-dashboard` holds `dashboards/blitz-engine.json` under the `grafanaDashboard.labels` (`grafana_dashboard: "1"`) that the Grafana sidecar watches.

### 8.3 Chart Verification
- `hack/test-helm.sh` renders the chart in the HPA, Canary, static, ServiceMonitor and Grafana dashboard profiles and asserts every value in section 8.2 (POSIX `sh`, needs `helm` on `PATH`).
- Rendered manifests are validated with `kubeconform -strict` against the Kubernetes schemas and the CRDs catalog (ServiceMonitor).

### 8.4 Monitoring on Kind (`deploy/kind/monitoring`)
- `make monitoring-up` installs `kube-prometheus-stack` 96.13.1 as release `monitoring` in namespace `monitoring`, trimmed for a laptop: Prometheus Operator, one Prometheus, kube-state-metrics and Grafana. Alertmanager, node-exporter, control-plane scraping and the bundled rules and dashboards are off.
- Prometheus selects every ServiceMonitor in the cluster. When the cluster has the Prometheus Operator, the Kind deploy targets turn on `serviceMonitor` (5s interval) and `grafanaDashboard`, so switching between HPA and Canary mode never drops the monitoring.
- Grafana has no password to share: anonymous access is read-only (`Viewer`), the login form is off, and the Service is `ClusterIP`, reachable only with `make grafana` (`http://localhost:3000`).
- **Dashboard (`deploy/helm/blitz-engine/dashboards/blitz-engine.json`, UID `blitz-engine`):** the file loaded on Kind is the one to import elsewhere; the data source, namespace and service are dashboard variables. Panels: request rate by version, ready pods against the HPA's desired count, CPU as a percentage of the request against the HPA target, latency p50/p95/p99, simulated seasons per second, traffic share by version, and failed requests. CPU comes from the engine's own `process_cpu_seconds_total`; pod and HPA panels need kube-state-metrics.

---

## 9. CI/CD & Automation

- **`Makefile`** (`make help` lists every target; on Windows run it from Git Bash). Variables: `CLUSTER=blitz`, `NAMESPACE=blitz`, `RELEASE=blitz-engine`, `IMAGE=blitz-engine`, `LOADGEN_IMAGE=blitz-loadgen`, `TAG=dev`, `IMAGE_SIZE_LIMIT=15000000`, `KUBECONFORM_VERSION=v0.8.0`, `GOVULNCHECK_VERSION=v1.11.0`, `KPS_VERSION=96.13.1` (kube-prometheus-stack), `COVERAGE_MIN=80`.
  - Go: `fmt`, `fmt-check`, `vet`, `lint`, `test` (`hack/test.sh`: race detector, and fails when total statement coverage is below `COVERAGE_MIN` percent), `test-docker` (same in a `golang` container, the default for `check` on Windows), `bench` (fails unless `BenchmarkSimulateSingleIteration` reports `0 allocs/op`), `vuln` (`govulncheck`; fails when the code reaches a known vulnerability in a dependency or in the Go standard library), `build`, `check` (all static checks and tests).
  - Helm: `helm-lint`, `helm-test` (`hack/test-helm.sh`), `helm-validate` (kubeconform on the default, canary and monitoring profiles).
  - Images: `docker-build` (engine + loadgen), `docker-size` (the `< 15 MB` gate).
  - Kind: `kind-up`, `kind-down`, `kind-load`, `deploy` (HPA mode), `deploy-canary` (Canary 90/10 mode), `smoke`, `e2e` (build → cluster → load → deploy → smoke).
  - Monitoring: `monitoring-up`, `grafana` (port-forward to `localhost:3000`), `demo` (build → cluster → load → monitoring → deploy → `verify-monitoring`).
  - Live checks: `load` (in-cluster `blitz-loadgen`, `LOAD_ARGS`), `verify-hpa` (acceptance 6: switches to HPA mode, waits for a 1-replica baseline, loads the Service until replicas exceed 1, stops the load and waits for 1 replica), `verify-canary` (acceptance 7: switches to Canary mode, waits for all 10 endpoints, runs `blitz-loadgen --keepalive=false` for 60s at 50 rps and requires a `v2-canary` share within `[6%, 14%]` with 0 errors), `verify-monitoring` (acceptance 9).
- **Smoke test (`hack/smoke.sh`):** first waits until no release pod is terminating (pods removed by an upgrade keep serving through their readiness drain and answer `/readyz` with `503`), then runs from a short-lived in-cluster `curlimages/curl` pod, so requests traverse the Service and the NetworkPolicy; checks `/healthz` (`"status":"ok"`), `/readyz` (`"status":"ready"`), `POST /api/v1/simulate` (200, `X-App-Version` header, 32 teams) and `/metrics` (`blitz_http_requests_total`). Every request has a 10s limit.
- **GitHub Actions (`.github/workflows/ci.yaml`)** on pull requests and pushes to `main`; read-only token, third-party actions pinned by commit SHA, superseded runs canceled:
  1. `lint`: `golangci-lint` (v2.15.0), `make fmt-check vet`.
  2. `test`: `make test bench` (race tests with the coverage gate, plus the zero-allocation gate).
  3. `helm`: `make helm-lint helm-test helm-validate` (Helm v3.22.2).
  4. `e2e` (after 1–3): build `blitz-engine:ci` and `blitz-loadgen:ci`, verify size `< 15 MB`, spin up an ephemeral Kind cluster, load the images, deploy the chart (`--wait`), and run the smoke test. Dumps cluster state on failure.
- **Security (`.github/workflows/security.yaml`)** on pull requests, pushes to `main` and weekly, because new vulnerabilities are published for code that has not changed:
  1. `govulncheck`: `make vuln`, with the Go version from `go.mod`.
  2. `codeql`: CodeQL for the Go code (traced through `make build`) and for the workflows themselves. Token permissions: `contents: read`, `security-events: write`. Skipped while the repository is private, where code scanning needs a paid plan.
- **Dependabot (`.github/dependabot.yml`):** weekly grouped updates for Go modules and GitHub Actions, with a 7-day cooldown on new releases. The Docker base images are bumped by hand (section 7).
- **Release (`.github/workflows/release.yaml`)** on a pushed `v*.*.*` tag (whose commit has already passed CI on `main`):
  1. `images`: for `blitz-engine` (default stage) and `blitz-loadgen` (`--target loadgen`), Buildx builds `linux/amd64` and `linux/arm64` (cross-compiled through `$BUILDPLATFORM`/`$TARGETARCH`, no QEMU) and pushes to `ghcr.io/<owner>/<image>` with tags `<major>.<minor>.<patch>`, `<major>.<minor>` and `latest` (a pre-release tag such as `v1.1.0-rc.1` gets only `1.1.0-rc.1`: never `latest` or `<major>.<minor>`), OCI labels from `docker/metadata-action`, and an SBOM attestation. Token permissions: `contents: read`, `packages: write`. Packages published this way inherit the repository's visibility, so a public repository gives anonymously pullable images.
  2. `release` (after 1): creates the GitHub Release for the tag with the matching `## [vX.Y.Z]` section of `CHANGELOG.md` as notes (without link reference definitions), marked as a pre-release when the tag has a `-` suffix, and fails if that section is missing. Token permission: `contents: write`.
- The live HPA, canary and monitoring checks are not part of CI: they take minutes and need a quiet host to measure CPU-driven scaling.

---

## 10. Bilingual Documentation

- Root directory maintains two synchronized showcase files:
  - `README.md` (English — international default)
  - `README.pt-BR.md` (Brazilian Portuguese — tailored for Brazilian recruiters and engineers)
- Both files include cross-language navigation links at the top and must be updated together whenever architecture, commands, or benchmark results change.
- The READMEs stay short: a recording of the system scaling, the problem and solution, architecture, trade-offs, quick start, quality gates and roadmap. Details go to `docs/` (English only): `docs/development.md` and `docs/live-checks.md`.

---

## 11. Acceptance Criteria

1. `make test` passes with zero race conditions and at least 80% total statement coverage.
2. Benchmark of a single Monte Carlo iteration confirms `0 allocs/op` in the hot path.
3. `SIGTERM` flips `/readyz` to `503` immediately, waits 3s, and drains in-flight requests within 15s without dropping active connections.
4. Multi-stage Distroless image builds cleanly with `CGO_ENABLED=0`, runs as `UID 65532`, and measures `< 15 MB`.
5. `helm lint` and `helm template` pass for both default (HPA) and Canary (`--set canary.enabled=true`) profiles.
6. Under load from `blitz-loadgen`, HPA scales `blitz-engine-stable` out above 1 replica and scales back down after cooldown.
7. Under Canary 90/10 deployment, `blitz-loadgen` reports ~90% `v1-stable` and ~10% `v2-canary` distribution via `X-App-Version`.
8. GitHub Actions CI pipeline passes end-to-end including ephemeral Kind smoke test.
9. On Kind, Prometheus scrapes every ready `blitz-engine` pod through the ServiceMonitor, kube-state-metrics reports the HPA, and Grafana serves the provisioned dashboard to an anonymous viewer.
