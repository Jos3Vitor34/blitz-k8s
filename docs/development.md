# Development guide

How to run, test, deploy and release `blitz-k8s` beyond the quick start in the [README](../README.md). API contracts, metrics and every chart value are in [`SPEC.md`](../SPEC.md).

## Prerequisites

| Tool | Version | Needed for |
| :--- | :--- | :--- |
| Docker | any recent version | images, the Kind cluster, race tests on Windows |
| Go | 1.27.5 (`go` directive in `go.mod`) | running from source, tests |
| GNU `make` | any | every target below |
| `golangci-lint` | v2.15.0 | `make lint`, `make check` |
| `kind` | v0.33.0 | cluster targets |
| `helm` | v3.22.2 | chart and cluster targets |
| `kubectl` | close to the cluster version (v1.37) | cluster targets |

On Windows, run `make` from Git Bash. `make help` lists every target.

## Run from source

```bash
# API on :8080
go run ./cmd/server

# Load generator (every flag is optional; defaults shown)
go run ./cmd/loadgen \
  --url http://localhost:8080/api/v1/simulate \
  --rps 50 --duration 30s --concurrency 16 \
  --simulations 10000 --upset-factor 0.15 --chaos-ms 0 --timeout 10s --keepalive=true

# Hardened image, built locally and labeled as another version
docker build -t blitz-engine:dev .
docker run --rm --read-only -p 8080:8080 -e APP_VERSION=v2-canary blitz-engine:dev
```

Every response carries the `X-App-Version` header (`v1-stable` or `v2-canary`), which the load generator uses to report the traffic split. The same `seed` returns the same `results` on any machine; without a `seed`, every run is random.

`blitz-loadgen` prints total requests, achieved RPS, success and error rates, latency percentiles and the split by version. It exits with `1` when no request succeeded. `kube-proxy` balances TCP connections and not requests, so measure a canary split from inside the cluster with `--keepalive=false`, which opens one connection per request. The published image is `ghcr.io/jos3vitor34/blitz-loadgen:1.0.0`.

### Changing the Go version

Both base images in the `Dockerfile` are pinned by multi-arch digest. When changing `GO_VERSION`, also pass `--build-arg GOLANG_DIGEST=<sha256:...>`, or Docker keeps using the pinned digest. Get it with `docker buildx imagetools inspect golang:<version>-alpine`. Keep `GO_VERSION` (`Makefile` and `Dockerfile`), `GOLANG_DIGEST` and the `go` directive in `go.mod` on the same patch release.

## Tests

```bash
make check           # gofmt, vet, golangci-lint, race tests with coverage, Helm lint and render tests
make bench           # benchmarks; fails unless a simulated season reports 0 allocs/op
make vuln            # govulncheck: known vulnerabilities the code can reach
make helm-validate   # kubeconform against the Kubernetes and ServiceMonitor schemas
make e2e             # images, Kind cluster, deploy and an in-cluster smoke test
```

The race detector needs cgo and a C compiler. On Windows, `make check` runs those tests in a `golang` container (`make test-docker`). The tests fail when total coverage drops below 80%.

| Package | Coverage | What the tests cover |
| :--- | :--- | :--- |
| `internal/telemetry` | 100.0% | Isolated registry, metric names and labels, dashboard queries |
| `internal/simulator` | 92.5% | Odds that add up to 100%, seeded results identical for any worker count, validation, cancellation, concurrent safety |
| `internal/httpapi` | 86.3% | Request validation, JSON contract, `X-App-Version`, probes, metrics |
| `cmd/loadgen` | 81.3% | Percentiles, split by version, error classification, cancellation, flags, keep-alive modes |
| `cmd/server` | 54.2% | Graceful shutdown over a real listener; `main` and `run` only wire the process |

| Benchmark (Intel Core Ultra 9 275HX, 24 threads) | Time | Memory |
| :--- | :--- | :--- |
| `BenchmarkSimulateSingleIteration` (one season and playoffs) | 0.9 to 1.1 µs | 0 B, **0 allocs** |
| `BenchmarkRun10000` (10,000 seasons on 24 workers) | 1.0 to 1.2 ms | 32 KB, 82 allocs (worker setup, none per season) |

## Kind cluster

```bash
make demo              # images, cluster, Prometheus, Grafana, release and verification
make deploy            # HPA mode: 1 to 5 stable pods
make deploy-canary     # canary mode: 9 stable pods and 1 canary pod, HPA off
make load LOAD_ARGS="--rps 40 --duration 2m --simulations 20000 --keepalive=false"
make verify-hpa        # live: load scales the pods out, then back to 1
make verify-canary     # live: measures the split by X-App-Version
make verify-monitoring # live: every pod is scraped and Grafana serves the dashboard
make kind-down         # delete the cluster
```

Cluster targets always name the `kind-blitz` context, so they never touch the cluster your `kubectl` currently points at. The smoke test and the load run in pods inside the cluster: they go through the Service and the NetworkPolicy like real traffic. A `port-forward` would send everything to a single pod.

## Prometheus and Grafana

`make demo` installs a trimmed [`kube-prometheus-stack`](https://github.com/prometheus-community/helm-charts/tree/main/charts/kube-prometheus-stack) next to the release. `make grafana` opens the dashboard at `http://localhost:3000`, read-only and without login.

To use the dashboard in another Grafana, import [`blitz-engine.json`](../deploy/helm/blitz-engine/dashboards/blitz-engine.json) under **Dashboards → New → Import**, then choose the data source, namespace and service at the top. The pod, HPA and CPU panels need `kube-state-metrics`.

The smallest latency bucket is 5 ms, so percentiles below that are interpolated.

## Helm chart

```bash
# HPA mode (default); needs metrics-server
helm install blitz-engine deploy/helm/blitz-engine \
  --set image.repository=ghcr.io/jos3vitor34/blitz-engine --set image.tag=1.0.0

# Canary 90/10
helm install blitz-engine deploy/helm/blitz-engine \
  --set image.repository=ghcr.io/jos3vitor34/blitz-engine --set image.tag=1.0.0 \
  --set canary.enabled=true --set autoscaling.enabled=false
```

| Option | Effect |
| :--- | :--- |
| `canary.imageTag` | Runs a different build in the canary pod |
| `serviceMonitor.enabled` | Adds a `ServiceMonitor` (needs the Prometheus Operator) |
| `grafanaDashboard.enabled` | Adds the dashboard as a `ConfigMap` for the Grafana sidecar |

Both modes run as a non-root user with a read-only filesystem, set CPU and memory requests and limits, and include a `PodDisruptionBudget` and a default-deny `NetworkPolicy` that only accepts TCP `8080`.

## CI, security and releases

- [`ci.yaml`](../.github/workflows/ci.yaml): lint, race tests with the coverage and zero-allocation gates, chart checks, the 15 MB image limit and a smoke test on a new Kind cluster.
- [`security.yaml`](../.github/workflows/security.yaml): `govulncheck` and CodeQL on pull requests, on `main` and weekly. Dependabot proposes Go module and GitHub Actions updates.
- [`release.yaml`](../.github/workflows/release.yaml): a `v*.*.*` tag publishes both images for `linux/amd64` and `linux/arm64` to GHCR, with an SBOM, and creates the GitHub Release from the matching [`CHANGELOG.md`](../CHANGELOG.md) section.

The live HPA, canary and monitoring checks stay out of CI: they take minutes and need a quiet machine to measure CPU-driven scaling. Their latest output is in [`live-checks.md`](./live-checks.md).
