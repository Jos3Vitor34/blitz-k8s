# blitz-k8s

**English** | [Português (Brasil)](./README.pt-BR.md)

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
- **Kubernetes & Helm v3:** Multi-node local `kind` cluster (1 control-plane + 2 workers) with `metrics-server`, `HPA v2` (`autoscaling/v2`), `PodDisruptionBudget`, default-deny `NetworkPolicy`, Canary 90/10 release mode, and `ServiceMonitor`.
- **CI/CD:** `Makefile` automation + GitHub Actions running `golangci-lint`, `go test -race -cover ./...`, `helm lint`, and an ephemeral `kind` cluster smoke test.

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

> Building requires Go 1.27 (the `go` directive in `go.mod`; dependencies need Go >= 1.26). Both Dockerfile base images are pinned by multi-arch digest: when changing `GO_VERSION`, also pass `--build-arg GOLANG_DIGEST=<sha256:...>` (from `docker buildx imagetools inspect golang:<version>-alpine`), or Docker keeps using the pinned digest. For `DISTROLESS_DIGEST`, inspect `gcr.io/distroless/static-debian12:nonroot` (see `SPEC.md` §7).

### Helm Chart

`deploy/helm/blitz-engine` ships two release profiles:

```bash
# HPA mode (default): blitz-engine-stable autoscales 1..5 pods at 60% CPU (needs metrics-server)
helm install blitz-engine deploy/helm/blitz-engine

# Canary 90/10 mode: 9 x v1-stable + 1 x v2-canary behind one Service (HPA off)
helm install blitz-engine deploy/helm/blitz-engine --set canary.enabled=true --set autoscaling.enabled=false
```

Both profiles enforce the non-root/read-only security context, `100m/64Mi` requests and `500m/128Mi` limits, a `PodDisruptionBudget` (`minAvailable: 1`), and a default-deny `NetworkPolicy` (ingress on TCP `8080` only). `--set serviceMonitor.enabled=true` adds a Prometheus Operator `ServiceMonitor`; `--set canary.imageTag=<tag>` rolls a different build to the canary.

```bash
make helm-lint helm-test helm-validate   # lint, render tests, kubeconform schema validation
```

---

## Kind Cluster, Makefile & Live Checks

Prerequisites: Docker, `kind` v0.33.0, `helm` v3.22.2, `kubectl`, GNU `make`, Go 1.27. On Windows, run `make` from Git Bash. `make help` lists every target.

```bash
make check                       # gofmt, vet, golangci-lint, race tests, Helm lint + render tests
make e2e                         # build images -> Kind cluster (1 control-plane + 2 workers, metrics-server)
                                 # -> load images -> helm deploy (HPA mode) -> in-cluster smoke test
make verify-hpa                  # live: load drives scale-out above 1 replica, then back to 1
make verify-canary               # live: Canary 90/10 mode, measures the X-App-Version split
make load LOAD_ARGS="--rps 40 --duration 2m --simulations 20000"   # ad hoc in-cluster load
make kind-down                   # delete the cluster
```

Every cluster target names the `kind-blitz` context explicitly, so the current kubectl context is never used. The smoke test and the load run from pods inside the cluster: they go through the Service and the NetworkPolicy like real traffic, and `kube-proxy` balances them across all pods (a `port-forward` would pin one pod).

**Measured on Kind (kindest/node v1.37.0, 2026-12-18):**

| Check | Result |
| :--- | :--- |
| Image size | `blitz-engine` 14.94 MB (uncompressed layers), budget 15 MB |
| HPA scale-out | 40 rps × 20,000 simulations: CPU 349–500% of requests; desired 3 after ~30s, 3 pods at ~47s (check passes and stops the load); desired had already reached 5 (max), so 5 pods followed at ~57s |
| HPA scale-down | load stopped → CPU back to 1% in ~40s → 60s stabilization window → 1 pod ~104s after the load stopped |
| Canary 90/10 | 3,015 requests at 50 rps with `--keepalive=false`: 90.22% `v1-stable` / 9.78% `v2-canary`, 0 errors, p50 1.8 ms |

CI (`.github/workflows/ci.yaml`) runs lint, race tests + the zero-allocation benchmark gate, the Helm checks, then builds `blitz-engine:ci`, enforces the 15 MB budget, and smoke-tests a fresh Kind cluster. The live HPA and canary checks stay local: they take minutes and need a quiet host to measure CPU-driven scaling.

---

## Project Documentation

- [`SPEC.md`](./SPEC.md) — Complete technical specification (API contracts, JSON schemas, Prometheus metrics, Kubernetes/Helm specs, and acceptance criteria).
- [`CLAUDE.md`](./CLAUDE.md) — Architecture and engineering rules for consistent implementation.
- [`data/teams.json`](./data/teams.json) — Embedded 32-team NFL Elo dataset.

---

## Status

> Done: Go simulation engine, HTTP server with graceful shutdown, Prometheus telemetry, `blitz-loadgen`, the Distroless Docker image, the Helm chart (HPA v2 and Canary 90/10 profiles), the Kind cluster with live HPA and canary checks, the `Makefile`, and the GitHub Actions CI pipeline.
