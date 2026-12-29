# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/). The release workflow publishes the
section whose heading matches the pushed tag.

## [Unreleased]

### Added

- Grafana dashboard in the Helm chart (`grafanaDashboard.enabled`), importable
  into any Grafana: traffic, pods against the HPA, CPU, latency, canary split and
  failed requests.
- Prometheus and Grafana on the Kind cluster: `make demo` brings everything up in
  one command, `make grafana` opens the dashboard and `make verify-monitoring`
  checks it live.
- Tests fail when total statement coverage drops below 80%.
- `docs/development.md` and `docs/live-checks.md`, with the details that used to
  be in the README.

### Changed

- README rewritten in both languages: a recording of the autoscaling, Mermaid
  diagrams, technical decisions and trade-offs, and a roadmap.

## [v1.0.0] - 2026-12-29

First release: every acceptance criterion in `SPEC.md` section 11 is met.

### Added

- `blitz-engine`: concurrent Monte Carlo NFL season and playoff simulator with
  per-worker `math/rand/v2` PCG generators, `0 allocs/op` per iteration, and
  cooperative `context.Context` cancellation. A seeded run gives the same results
  for any worker count.
- HTTP API on the stdlib `net/http` mux: `POST /api/v1/simulate`, `/healthz`,
  `/readyz`, `/metrics`, `X-App-Version` on every response, `upset_factor`
  variance and `chaos_ms` latency injection.
- Graceful shutdown: readiness flips to `503` at once, a 3-second drain delay,
  then a 15-second in-flight drain, covered by tests over a real listener.
- Isolated Prometheus registry with request, latency, simulation and in-flight
  metrics.
- `blitz-loadgen`: constant-rate load generator with latency percentiles and the
  traffic split by `X-App-Version`; `--keepalive=false` for per-request balancing.
- Distroless, non-root image under 15 MB, base images pinned by digest.
- Helm chart with HPA v2 (1..5 pods at 60% CPU) and Canary 90/10 profiles,
  `PodDisruptionBudget`, default-deny `NetworkPolicy`, optional `ServiceMonitor`,
  render tests and kubeconform validation.
- Kind cluster (1 control-plane + 2 workers, metrics-server), `Makefile`
  automation, live HPA and canary checks.
- GitHub Actions: lint, race tests, zero-allocation benchmark gate, Helm checks,
  image size gate and a Kind smoke test on every pull request; on a version tag,
  multi-arch (`amd64`, `arm64`) images on GHCR and a GitHub Release.
- Security: `govulncheck` and CodeQL on every pull request and weekly, Dependabot
  updates, and a `SECURITY.md` policy.

[v1.0.0]: https://github.com/Jos3Vitor34/blitz-k8s/releases/tag/v1.0.0
