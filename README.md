# blitz-k8s

**English** | [Português (Brasil)](./README.pt-BR.md)

[![CI](https://github.com/Jos3Vitor34/blitz-k8s/actions/workflows/ci.yaml/badge.svg?branch=main)](https://github.com/Jos3Vitor34/blitz-k8s/actions/workflows/ci.yaml)
[![Release](https://img.shields.io/github/v/release/Jos3Vitor34/blitz-k8s)](https://github.com/Jos3Vitor34/blitz-k8s/releases)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](./LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go)](https://go.dev/)
[![Kubernetes](https://img.shields.io/badge/Kubernetes-Kind%20%2F%20Helm%20v3-326CE5?logo=kubernetes)](https://kubernetes.io/)
[![Prometheus](https://img.shields.io/badge/Observability-Prometheus-E6522C?logo=prometheus)](https://prometheus.io/)

> A lean, zero-cost, cloud-native **NFL Monte Carlo Season & Playoff Simulation Engine** built in **concurrent Go** and engineered to demonstrate **Kubernetes Horizontal Pod Autoscaling (HPA v2)**, **Canary Deployments (90/10)**, **Distroless container hardening**, and **Prometheus telemetry**.

---

## Architecture Overview

`blitz-k8s` consists of two Go binaries and a production-grade Kubernetes/Helm deployment topology:

1. **`blitz-engine` (`cmd/server`)** — Stateless HTTP API built with the Go standard library `net/http` routing:
   - Concurrent Monte Carlo worker pool (`internal/simulator`) using per-worker `math/rand/v2` PCG generators, zero hot-path heap allocations, and cooperative `context.Context` cancellation.
   - All 32 NFL teams and baseline Elo ratings embedded directly into the binary via `//go:embed` (`data/teams.json`) — no database or writable filesystem required.
   - Controlled variance (`upset_factor`) and latency injection (`chaos_ms`) for resilience and autoscaling experiments.
   - Graceful shutdown with immediate `/readyz` -> `503` transition, a 3-second EndpointSlice drain delay, and a 15-second in-flight request drain window.
   - Isolated Prometheus registry (`internal/telemetry`) exposing request rates, latency histograms, simulation throughput, and in-flight gauges.

2. **`blitz-loadgen` (`cmd/loadgen`)** — Concurrent CLI load generator:
   - Constant-rate pacing via `golang.org/x/time/rate` and bounded worker concurrency.
   - Reports total requests, success/error rates, latency percentiles (`p50`, `p95`, `p99`), and live traffic split by `X-App-Version` (`v1-stable` vs. `v2-canary`).

```text
                       ┌──────────────────────┐
                       │    blitz-loadgen     │
                       │  (rate-limited CLI)  │
                       └──────────┬───────────┘
                                  │ HTTP POST /api/v1/simulate
                                  ▼
                       ┌──────────────────────┐
                       │   K8s Service :80    │
                       │  (app: blitz-engine) │
                       └────┬────────────┬────┘
                    90%     │            │     10%
            ┌───────────────┘            └───────────────┐
            ▼                                            ▼
┌────────────────────────┐                   ┌────────────────────────┐
│  blitz-engine-stable   │                   │  blitz-engine-canary   │
│  APP_VERSION=v1-stable │                   │  APP_VERSION=v2-canary │
│  HPA v2 (1..5) / 9 rep │                   │  1 replica             │
└───────────┬────────────┘                   └───────────┬────────────┘
            └─────────────────────┬──────────────────────┘
                                  ▼
                       ┌──────────────────────┐
                       │  Prometheus /metrics │
                       │   (ServiceMonitor)   │
                       └──────────────────────┘
```

---

## Tech Stack & Cloud-Native Standards

- **Go 1.27:** `net/http` (stdlib routing), `math/rand/v2`, `embed`, `log/slog`, `os/signal`, `prometheus/client_golang`, `golang.org/x/time/rate`, `golang.org/x/sync/errgroup`.
- **Container Hardening:** Multi-stage `Dockerfile` (`CGO_ENABLED=0`) on `gcr.io/distroless/static-debian12:nonroot` (base images pinned by digest, `UID 65532`, `< 15 MB`, `readOnlyRootFilesystem: true`, `capabilities.drop: ["ALL"]`).
- **Kubernetes & Helm v3:** Multi-node local `kind` cluster (1 control-plane + 2 workers) with `metrics-server`, `HPA v2` (`autoscaling/v2`), `PodDisruptionBudget`, default-deny `NetworkPolicy`, Canary 90/10 release mode, `ServiceMonitor`, and an importable Grafana dashboard.
- **CI/CD:** `Makefile` automation + GitHub Actions running `golangci-lint`, `go test -race -cover ./...`, `helm lint`, `govulncheck`, CodeQL, and an ephemeral `kind` cluster smoke test; version tags publish multi-arch images to GHCR and a GitHub Release.

---

## API Endpoints

| Method | Path | Description |
| :--- | :--- | :--- |
| `POST` | `/api/v1/simulate` | Runs `N` Monte Carlo NFL season simulations (`1..250000`, default `10000`) with optional `upset_factor` and `chaos_ms` |
| `GET` | `/healthz` | Liveness probe (`200 OK`) |
| `GET` | `/readyz` | Readiness probe (`200 OK`, flips immediately to `503` on `SIGTERM`) |
| `GET` | `/metrics` | Prometheus metrics endpoint |

Every response propagates `X-App-Version` (`v1-stable` or `v2-canary`).

---

## Quick Start

### Run the published image

Each release publishes multi-arch images (`linux/amd64`, `linux/arm64`) to GHCR, so no clone or Go toolchain is needed:

```bash
docker run --rm --read-only -p 8080:8080 ghcr.io/jos3vitor34/blitz-engine:1.0.0

curl -si -X POST localhost:8080/api/v1/simulate \
  -H 'Content-Type: application/json' \
  -d '{"simulations":20000,"upset_factor":0.15,"seed":42}'
```

Response (`results` lists all 32 teams, sorted by Super Bowl odds; the first two are shown):

```text
HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
X-App-Version: v1-stable
X-Content-Type-Options: nosniff
```

```json
{
  "app_version": "v1-stable",
  "simulations": 20000,
  "upset_factor": 0.15,
  "duration_ms": 6.89,
  "workers": 24,
  "results": [
    {
      "team_id": "KC",
      "name": "Kansas City Chiefs",
      "conference": "AFC",
      "division": "West",
      "elo": 1690,
      "playoff_pct": 89.55,
      "division_win_pct": 66.45,
      "conference_win_pct": 23.95,
      "super_bowl_win_pct": 13.78
    },
    {
      "team_id": "PHI",
      "name": "Philadelphia Eagles",
      "conference": "NFC",
      "division": "East",
      "elo": 1685,
      "playoff_pct": 86.37,
      "division_win_pct": 65.35,
      "conference_win_pct": 23.31,
      "super_bowl_win_pct": 13.17
    }
  ]
}
```

The same `seed` returns the same `results` on any machine, whatever the number of `workers`; without a `seed`, every run is random.

`GET /readyz` answers `{"status":"ready","version":"v1-stable"}` and `GET /metrics` exposes the `blitz_*` series. The load generator image is `ghcr.io/jos3vitor34/blitz-loadgen:1.0.0`.

### Run from source

```bash
# Run the API locally
go run ./cmd/server

# Generate load (all flags optional; defaults shown)
go run ./cmd/loadgen \
  --url http://localhost:8080/api/v1/simulate \
  --rps 50 --duration 30s --concurrency 16 \
  --simulations 10000 --upset-factor 0.15 --chaos-ms 0 --timeout 10s --keepalive=true

# Build and run the hardened Distroless image (14.9 MB, UID 65532)
docker build -t blitz-engine:dev .
docker run --rm --read-only -p 8080:8080 -e APP_VERSION=v2-canary blitz-engine:dev
```

`blitz-loadgen` prints a consolidated report: total requests, achieved RPS, success/error rates (`4xx`/`5xx`/transport), latency `min`/`p50`/`p95`/`p99`/`max`, and the traffic split by `X-App-Version`. It exits with `1` if no request succeeded, so it can gate CI smoke tests. kube-proxy balances per TCP connection, so measure a canary split with `--keepalive=false` (one connection per request) from inside the cluster.

> Building requires Go 1.27.5 (the `go` directive in `go.mod`; dependencies need Go >= 1.26). Both Dockerfile base images are pinned by multi-arch digest: when changing `GO_VERSION`, also pass `--build-arg GOLANG_DIGEST=<sha256:...>` (from `docker buildx imagetools inspect golang:<version>-alpine`), or Docker keeps using the pinned digest. For `DISTROLESS_DIGEST`, inspect `gcr.io/distroless/static-debian12:nonroot` (see `SPEC.md` §7).

### Helm Chart

`deploy/helm/blitz-engine` ships two release profiles:

```bash
# HPA mode (default): blitz-engine-stable autoscales 1..5 pods at 60% CPU (needs metrics-server)
helm install blitz-engine deploy/helm/blitz-engine

# Canary 90/10 mode: 9 x v1-stable + 1 x v2-canary behind one Service (HPA off)
helm install blitz-engine deploy/helm/blitz-engine --set canary.enabled=true --set autoscaling.enabled=false

# Any cluster, pulling the published image instead of a locally loaded one
helm install blitz-engine deploy/helm/blitz-engine \
  --set image.repository=ghcr.io/jos3vitor34/blitz-engine --set image.tag=1.0.0
```

Both profiles enforce the non-root/read-only security context, `100m/64Mi` requests and `500m/128Mi` limits, a `PodDisruptionBudget` (`minAvailable: 1`), and a default-deny `NetworkPolicy` (ingress on TCP `8080` only). `--set serviceMonitor.enabled=true` adds a Prometheus Operator `ServiceMonitor`; `--set grafanaDashboard.enabled=true` adds the Grafana dashboard as a `ConfigMap` for the Grafana sidecar; `--set canary.imageTag=<tag>` rolls a different build to the canary.

```bash
make helm-lint helm-test helm-validate   # lint, render tests, kubeconform schema validation
```

---

## Performance & Test Coverage

Measured with `go test -bench=. -benchmem ./internal/simulator/` (Go 1.27.5, Intel Core Ultra 9 275HX, 24 threads) and `go test -cover ./...`:

| Benchmark | Time | Memory |
| :--- | :--- | :--- |
| `BenchmarkSimulateSingleIteration` (one regular season + playoffs) | ~0.9–1.1 µs/op | 0 B/op, **0 allocs/op** |
| `BenchmarkRun10000` (10,000 seasons across 24 workers) | ~1.0–1.2 ms/op | 32 KB/op, 82 allocs/op (per-run worker setup, none per iteration) |

`make bench`, which also runs in CI, fails unless the single-iteration benchmark reports `0 allocs/op`.

| Package | Coverage | What the tests cover |
| :--- | :--- | :--- |
| `internal/telemetry` | 100.0% | Isolated registry, metric names and labels |
| `internal/simulator` | 92.5% | Probability invariants (all 32 teams, odds sum to 100%), seeded results identical for any worker count, validation, cancellation, concurrent safety |
| `internal/httpapi` | 86.3% | Request validation, JSON contract, `X-App-Version`, probes, metrics |
| `cmd/loadgen` | 81.3% | Percentiles, `X-App-Version` split, error classification, cancellation, flags, keep-alive modes |
| `cmd/server` | 54.2% | Graceful shutdown over a real listener: readiness flips at once, new connections still served during the drain delay, in-flight request completes, shutdown timeout returns an error (`main`/`run` only wire the process) |

Every package also passes `go test -race` (in CI, and through `make test-docker` on hosts without cgo).

---

## Kind Cluster, Makefile & Live Checks

Prerequisites: Docker, `kind` v0.33.0, `helm` v3.22.2, `kubectl`, GNU `make`, Go 1.27. On Windows, run `make` from Git Bash. `make help` lists every target.

```bash
make check                       # gofmt, vet, golangci-lint, race tests, Helm lint + render tests
make vuln                        # govulncheck: known vulnerabilities the code can reach
make e2e                         # build images -> Kind cluster (1 control-plane + 2 workers, metrics-server)
                                 # -> load images -> helm deploy (HPA mode) -> in-cluster smoke test
make demo                        # one command: images -> cluster -> Prometheus + Grafana -> release
make grafana                     # open the dashboard on http://localhost:3000 (read-only, no login)
make verify-monitoring           # live: Prometheus scrapes every pod, Grafana serves the dashboard
make verify-hpa                  # live: load drives scale-out above 1 replica, then back to 1
make verify-canary               # live: Canary 90/10 mode, measures the X-App-Version split
make load LOAD_ARGS="--rps 40 --duration 2m --simulations 20000"   # ad hoc in-cluster load
make kind-down                   # delete the cluster
```

Every cluster target names the `kind-blitz` context explicitly, so the current kubectl context is never used. The smoke test and the load run from pods inside the cluster: they go through the Service and the NetworkPolicy like real traffic, and `kube-proxy` balances them across all pods (a `port-forward` would pin one pod).

### Prometheus & Grafana

`make demo` installs [`kube-prometheus-stack`](https://github.com/prometheus-community/helm-charts/tree/main/charts/kube-prometheus-stack) (trimmed for a laptop) next to the release. With `make grafana` open, run `make verify-hpa` or `make verify-canary` in another terminal and watch the pods scale or the traffic split.

The dashboard covers request rate by version, ready pods against the HPA's desired count, CPU against the HPA target, latency p50/p95/p99, simulated seasons per second, traffic share by version, and failed requests. To use it in your own Grafana, import [`deploy/helm/blitz-engine/dashboards/blitz-engine.json`](./deploy/helm/blitz-engine/dashboards/blitz-engine.json) under **Dashboards → New → Import** and pick the data source, namespace and service at the top. The pod and HPA panels need `kube-state-metrics`.

**Measured on Kind (kindest/node v1.37.0, 2026-12-19):**

| Check | Result |
| :--- | :--- |
| Image size | `blitz-engine` 14.94 MB (uncompressed layers), budget 15 MB |
| HPA scale-out | 40 rps × 20,000 simulations: CPU 471–500% of requests; desired 3 after ~32s, 3 pods at ~48s (check passes and stops the load); desired had already reached 5 (max), so 5 pods followed at ~59s |
| HPA scale-down | load stopped → CPU back to 1% in ~42s → 60s stabilization window → 1 pod ~105s after the load stopped |
| Canary 90/10 | 3,015 requests at 50 rps with `--keepalive=false`: 90.05% `v1-stable` / 9.95% `v2-canary`, 0 errors, p50 1.73 ms |

<details>
<summary>Raw output: <code>make verify-hpa</code> (2026-12-19)</summary>

```text
$ make verify-hpa
waiting for a 1-replica baseline
t=   0s  replicas=1  desired=0  cpu=?%
load started: pod blitz-loadgen-hpa-1797687713-1961, 40 rps x 20000 simulations
t=   0s  replicas=1  desired=0  cpu=?%
t=   5s  replicas=1  desired=0  cpu=?%
t=  11s  replicas=1  desired=0  cpu=?%
t=  16s  replicas=1  desired=1  cpu=1%
t=  21s  replicas=1  desired=1  cpu=1%
t=  26s  replicas=1  desired=1  cpu=1%
t=  32s  replicas=1  desired=3  cpu=471%
t=  37s  replicas=1  desired=3  cpu=471%
t=  42s  replicas=1  desired=3  cpu=471%
t=  48s  replicas=3  desired=5  cpu=500%
PASS scale-out: replicas above 1
load stopped; waiting for scale-down (stabilization window 60s)
t=  48s  replicas=3  desired=5  cpu=500%
t=  54s  replicas=3  desired=5  cpu=500%
t=  59s  replicas=5  desired=5  cpu=250%
t=  64s  replicas=5  desired=5  cpu=250%
t=  69s  replicas=5  desired=5  cpu=250%
t=  75s  replicas=5  desired=5  cpu=70%
t=  80s  replicas=5  desired=5  cpu=70%
t=  85s  replicas=5  desired=5  cpu=70%
t=  90s  replicas=5  desired=5  cpu=1%
t=  96s  replicas=5  desired=5  cpu=1%
t= 101s  replicas=5  desired=5  cpu=1%
t= 106s  replicas=5  desired=5  cpu=1%
t= 111s  replicas=5  desired=5  cpu=1%
t= 116s  replicas=5  desired=5  cpu=1%
t= 122s  replicas=5  desired=5  cpu=1%
t= 127s  replicas=5  desired=5  cpu=1%
t= 133s  replicas=5  desired=5  cpu=1%
t= 138s  replicas=5  desired=1  cpu=1%
t= 143s  replicas=5  desired=1  cpu=1%
t= 148s  replicas=5  desired=1  cpu=1%
t= 153s  replicas=1  desired=1  cpu=1%
PASS scale-down: back to 1 replica
VERIFY-HPA OK
```

</details>

<details>
<summary>Raw output: <code>make verify-canary</code> (2026-12-19)</summary>

```text
$ make verify-canary
endpoints ready: 10/10

blitz-loadgen report
====================
Target         POST http://blitz-engine/api/v1/simulate
Payload        simulations=1000 upset_factor=0.15 chaos_ms=0
Concurrency    16 workers
Keep-alive     off
Duration       59.98s (planned 1m0s)
Requests       3015
Achieved RPS   50.26 (target 50.00)
Success (2xx)  3015 (100.00%)
Errors         0 (0.00%)  [4xx=0 5xx=0 transport=0 other=0]

Latency (ms)
  min   p50   p95   p99   max   mean
  1.15  1.73  2.54  2.99  4.77  1.86

Status codes
  200  3015

Traffic split by X-App-Version
  v1-stable  2715   90.05%  ####################################
  v2-canary  300     9.95%  ####
PASS canary share 9.95% within [6%, 14%]
VERIFY-CANARY OK
```

</details>

CI (`.github/workflows/ci.yaml`) runs lint, race tests + the zero-allocation benchmark gate, the Helm checks, then builds `blitz-engine:ci`, enforces the 15 MB budget, and smoke-tests a fresh Kind cluster. The live HPA and canary checks stay local: they take minutes and need a quiet host to measure CPU-driven scaling.

`.github/workflows/security.yaml` runs `govulncheck` and CodeQL on every pull request, on `main` and weekly, and Dependabot proposes Go module and GitHub Actions updates.

Pushing a `v*.*.*` tag runs `.github/workflows/release.yaml`: it builds both images for `linux/amd64` and `linux/arm64`, pushes them to GHCR (`<version>`, `<major>.<minor>` and `latest` tags, with an SBOM attestation), and creates the GitHub Release from the matching [`CHANGELOG.md`](./CHANGELOG.md) section.

---

## Project Documentation

- [`SPEC.md`](./SPEC.md) — Complete technical specification (API contracts, JSON schemas, Prometheus metrics, Kubernetes/Helm specs, and acceptance criteria).
- [`CLAUDE.md`](./CLAUDE.md) — Architecture and engineering rules for consistent implementation.
- [`data/teams.json`](./data/teams.json) — Embedded 32-team NFL Elo dataset.
- [`CHANGELOG.md`](./CHANGELOG.md) — Release notes.
- [`SECURITY.md`](./SECURITY.md) — How to report a vulnerability, scope and security practices.

---

## Status

> Done: Go simulation engine, HTTP server with graceful shutdown, Prometheus telemetry, `blitz-loadgen`, the Distroless Docker image, the Helm chart (HPA v2 and Canary 90/10 profiles), the Kind cluster with live HPA and canary checks, the `Makefile`, the GitHub Actions CI pipeline, and tagged releases with multi-arch images on GHCR.

---

## License

[MIT](./LICENSE)
