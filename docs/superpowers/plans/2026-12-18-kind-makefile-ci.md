# Kind Cluster, Makefile & CI Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A local multi-node Kind cluster with metrics-server, a `Makefile` that drives build → test → image → cluster → deploy → smoke/HPA/canary checks, and a GitHub Actions pipeline that runs lint, race tests, Helm checks, the image-size gate and a Kind smoke test.

**Architecture:** The `Makefile` stays thin: single-command targets inline, multi-step flows in `hack/*.sh` (POSIX `sh`, `set -eu`, cleanup via `trap`). CI calls the same `make` targets, so the Makefile is exercised on every PR. In-cluster load (HPA and canary checks) runs `blitz-loadgen` as a pod from a second image built off the same Dockerfile (`--target loadgen`), because `kubectl port-forward` pins every connection to one pod.

**Tech Stack:** Kind v0.33.0 (`kindest/node:v1.37.0`), metrics-server v0.9.2, Helm v3.22.2, kubeconform v0.8.0, GNU make, GitHub Actions (`actions/checkout` v7.0.1, `actions/setup-go` v7.1.0, `golangci/golangci-lint-action` v9.3.0 with golangci-lint v2.15.0, `azure/setup-helm` v5.1.0), Go 1.27.

**Spec:** `SPEC.md` §6 (loadgen), §7 (image), §8.1 (Kind), §9 (Makefile & CI), §11 acceptance criteria 4, 6, 7, 8; `CLAUDE.md` §6 and §8.3.

**Status:** implemented on `feat/kind-makefile-ci`. The task text below describes what was built; where the build departed from the first draft of this plan, see [As-built changes](#as-built-changes) at the end.

## Global Constraints

- Kind cluster: 1 `control-plane` + 2 `worker` nodes; metrics-server patched with `--kubelet-insecure-tls`.
- Image gate: final `blitz-engine` image `< 15 MB` (gate at 15,000,000 bytes), non-root UID `65532`.
- CI steps (SPEC §9): `golangci-lint`; `go test -race -cover ./...`; `helm lint`; build `blitz-engine:ci` and verify `< 15 MB`; ephemeral Kind cluster → load image → Helm deploy → rollout wait → smoke `/healthz`, `/readyz`, `/metrics`, `POST /api/v1/simulate`.
- HPA (acceptance 6): under `blitz-loadgen` load, `blitz-engine-stable` scales above 1 replica, then back down after cooldown.
- Canary (acceptance 7): `blitz-loadgen` reports ~90% `v1-stable` / ~10% `v2-canary`.
- Only approved Go deps; `log/slog`, stdlib-first. Everything in English. Third-party actions pinned by commit SHA with a version comment. Workflow `permissions: contents: read`.
- Recipes must work from Linux (CI) and from Git Bash on Windows (`export MSYS_NO_PATHCONV := 1`; Docker bind mounts use `$(CURDIR)`).
- Shared make variables (every task uses these names): `CLUSTER ?= blitz`, `NAMESPACE ?= blitz`, `RELEASE ?= blitz-engine`, `CHART := deploy/helm/blitz-engine`, `IMAGE ?= blitz-engine`, `LOADGEN_IMAGE ?= blitz-loadgen`, `TAG ?= dev`, `GO_VERSION ?= 1.27`, `KUBECONFORM_VERSION ?= v0.8.0`, `IMAGE_SIZE_LIMIT ?= 15000000`.

## Review Focus

1. **`make kind-up` on an existing cluster** — a second run must not fail or recreate the cluster; it still ensures metrics-server is patched and ready. Test: run `make kind-up` twice in Task 3, second run prints `cluster "blitz" already exists` and exits 0.
2. **A failing smoke/verify script leaves a stray pod behind** — the next run then trips over leftovers. Test: `make smoke` with no release deployed exits non-zero at once, and afterwards no `blitz-smoke-*` or `blitz-loadgen-*` pod remains (Task 3, Task 4). Pod names carry the time and the shell PID (`unique_name`), so two runs in the same second do not collide.
3. **Canary share measured while canary pods are still rolling out or not ready** — the split would read far from 10% and the check would flap. Test: `verify-canary.sh` waits for both Deployments' rollouts and for exactly 10 ready endpoints (9 stable + 1 canary) before load (Task 4).
4. **Keep-alive reuse skews the canary split** — with reused connections the share depends on how ~N connections landed, not on 3000 requests. Test: Go test that `--keepalive=false` opens one TCP connection per request (Task 1).
5. **Image tag drift between `kind load` and `helm upgrade`** — the pod would sit in `ErrImageNeverPull`/`ImagePullBackOff`. Both use `$(TAG)`; Helm sets `image.pullPolicy=Never` in Kind deploys so a missing image fails fast instead of trying a registry. Test: smoke after `make kind-load deploy` succeeds (Task 3).

---

### Task 1: `blitz-loadgen --keepalive` flag

**Files:**
- Modify: `cmd/loadgen/config.go` (`Config.KeepAlive bool`, default `true`, flag `--keepalive`), `cmd/loadgen/runner.go` (`newHTTPClient`: `DisableKeepAlives: !cfg.KeepAlive`), `cmd/loadgen/report.go` (report line `Keep-alive\ton|off` after `Concurrency`)
- Modify: `SPEC.md` §6.1 table + the kube-proxy note in §6.2
- Test: `cmd/loadgen/runner_test.go`, `cmd/loadgen/report_test.go` (or the existing config test location)

**Interfaces:**
- Produces: CLI flag `--keepalive` (bool, default `true`); Task 4 passes `--keepalive=false`.

- [ ] **Step 1: Write the failing tests**
  - `TestParseFlagsKeepAlive`: no flag → `cfg.KeepAlive == true`; `--keepalive=false` → `false`.
  - `TestRunWithoutKeepAliveOpensConnectionPerRequest`: `httptest.NewUnstartedServer` with `Config.ConnState` counting `http.StateNew`; run with `RPS: 200, Duration: 250ms, Concurrency: 2, KeepAlive: false`; assert `newConns == report.Total` and `report.Total >= 10`. Same run with `KeepAlive: true` asserts `newConns <= Concurrency`.
  - `TestReportShowsKeepAlive`: rendered report contains a `Keep-alive` line with `off` when disabled.
- [ ] **Step 2: Run** `go test ./cmd/loadgen/ -run 'KeepAlive' -v` — Expected: FAIL (`cfg.KeepAlive undefined`).
- [ ] **Step 3: Implement** the field, flag (`"reuse TCP connections across requests (disable to spread load per request across Service endpoints)"`), transport switch and report line. Update SPEC §6.1/§6.2 first.
- [ ] **Step 4: Run** `go test ./cmd/loadgen/ -v` and `go vet ./...` — Expected: PASS.
- [ ] **Step 5: Commit** `feat(loadgen): add --keepalive flag for per-request load balancing`

### Task 2: Makefile core targets and the loadgen image

**Files:**
- Create: `Makefile`
- Modify: `Dockerfile` (builder also compiles `/out/blitz-loadgen`; new stage `loadgen` on `gcr.io/distroless/static-debian12:nonroot`, `USER 65532:65532`, `ENTRYPOINT ["/blitz-loadgen"]`, placed **before** the final engine stage so a plain `docker build` still yields the engine; both base images pinned by multi-arch index digest via `GOLANG_DIGEST` / `DISTROLESS_DIGEST`)
- Modify: `.dockerignore` only if the build needs it (it should not)

**Interfaces:**
- Produces make targets: `help` (default; lists `##`-documented targets), `fmt` (`gofmt -s -w .`), `fmt-check` (fails listing files when `gofmt -s -l .` is non-empty), `vet`, `lint`, `test` (`go test -race -cover ./...`), `test-docker` (same in `golang:$(GO_VERSION)` container), `bench` (runs the simulator benchmarks and fails unless the `BenchmarkSimulateSingleIteration` line reports `0 allocs/op`), `build` (both binaries to `bin/`), `helm-lint`, `helm-test` (`sh hack/test-helm.sh`), `helm-validate` (render default/canary/ServiceMonitor profiles → `ghcr.io/yannh/kubeconform:$(KUBECONFORM_VERSION)` with the CRDs-catalog schema location), `docker-build` (`$(IMAGE):$(TAG)` and `$(LOADGEN_IMAGE):$(TAG)` via `--target loadgen`), `docker-size` (sums the uncompressed layer sizes from `docker history`, fails when the sum is `>= $(IMAGE_SIZE_LIMIT)`, prints the size in MB either way; `docker image inspect .Size` is not used because the containerd image store also counts compressed blobs), `check` (fmt-check + vet + lint + test + helm-lint + helm-test).

- [ ] **Step 1: RED** — `make help` → Expected: `No targets specified and no makefile found`. `make docker-size IMAGE_SIZE_LIMIT=1000` must later FAIL (gate can fail).
- [ ] **Step 2: Implement** `Makefile` (`.PHONY` all targets, `SHELL := sh`, `.DEFAULT_GOAL := help`) and the Dockerfile `loadgen` stage.
- [ ] **Step 3: GREEN** — `make help` lists every target; `make vet lint helm-test helm-validate` pass; `make docker-build docker-size` passes with size `< 15 MB`; `make docker-size IMAGE_SIZE_LIMIT=1000` exits non-zero; `docker run --rm blitz-loadgen:dev --help` prints the flag list including `-keepalive`; `docker build .` (no target) still produces the engine (`docker run` → `/healthz` 200).
- [ ] **Step 4: Commit** `build: add Makefile and loadgen image target`

### Task 3: Kind cluster, metrics-server, deploy and smoke test

**Files:**
- Create: `deploy/kind/cluster-config.yaml` (name-less; `kind: Cluster`, `apiVersion: kind.x-k8s.io/v1alpha4`, nodes `control-plane`, `worker`, `worker`, each `image: kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5`); delete `deploy/kind/.gitkeep`
- Create: `deploy/kind/metrics-server/kustomization.yaml` (metrics-server v0.9.2 `components.yaml` plus a JSON patch adding `--kubelet-insecure-tls`)
- Create: `hack/kind-up.sh` (create cluster `$CLUSTER` unless `kind get clusters` lists it; `kubectl apply -k deploy/kind/metrics-server`; `kubectl -n kube-system rollout status deployment/metrics-server --timeout=180s`; every call passes `--context kind-$CLUSTER`)
- Create: `hack/lib.sh` (shared helpers: `kctl` with an explicit context and namespace, `fail`, `delete_pod`, `unique_name`, `resolve_release`, `duration_seconds`, `wait_pod_done`, `start_loadgen`)
- Create: `hack/smoke.sh` (runs the checks **in-cluster** from a short-lived `curlimages/curl` pod against `http://$FULLNAME`, so traffic goes through the Service and the NetworkPolicy and nothing runs in the background on the host; first waits until no pod of the release is terminating; asserts `/healthz` 200 + `"status":"ok"`, `/readyz` 200 + `"status":"ready"`, `POST /api/v1/simulate` with `{"simulations":1000,"seed":42}` → 200, header `X-App-Version` present, 32 `"team_id"` entries, then `/metrics` contains `blitz_http_requests_total`; prints `SMOKE OK`)
- Modify: `Makefile` targets `kind-up`, `kind-down`, `kind-load` (`kind load docker-image $(IMAGE):$(TAG) $(LOADGEN_IMAGE):$(TAG) --name $(CLUSTER)`), `deploy` (`$(HELM_DEPLOY)`: reads the local image ID first, then `helm upgrade --install $(RELEASE) $(CHART) --kube-context kind-$(CLUSTER) -n $(NAMESPACE) --create-namespace --set image.repository=$(IMAGE) --set image.tag=$(TAG) --set image.pullPolicy=Never --set-string podAnnotations.blitz-engine/image-id=<id> --wait --timeout 3m`; the annotation rolls the pods when an image is rebuilt under the same tag), `deploy-canary` (same + `--set canary.enabled=true --set autoscaling.enabled=false`), `smoke`, `e2e` (runs `docker-build`, `kind-up`, `kind-load`, `deploy`, `smoke` as sequential `$(MAKE)` calls, so `make -j` cannot reorder them)

**Interfaces:**
- Consumes: `docker-build`, variables from Global Constraints.
- Produces: a running release `$(RELEASE)` in namespace `$(NAMESPACE)` of cluster `$(CLUSTER)`; `hack/*.sh` env contract `KUBE_CONTEXT`, `NAMESPACE`, `RELEASE`, `LOADGEN_IMAGE`. Scripts never assume the object names equal `$RELEASE`: `resolve_release` reads the Service name (`$FULLNAME`) from the `app.kubernetes.io/instance` label, because the chart names objects `<release>-blitz-engine` unless the release name already contains `blitz-engine`.

- [ ] **Step 1: RED** — `make kind-up` then `make smoke` before any deploy → Expected: FAIL at once (`no Service for release blitz-engine`), no leftover smoke pod.
- [ ] **Step 2: Implement** the config, scripts and targets.
- [ ] **Step 3: GREEN** — `make kind-up` (twice: second run reports the cluster exists and exits 0), `kubectl get nodes` shows 3 `Ready` nodes, `kubectl top nodes` returns data within 2 min, `make docker-build kind-load deploy smoke` → `SMOKE OK`.
- [ ] **Step 4: Commit** `feat(kind): add Kind cluster, metrics-server bootstrap and smoke test`

### Task 4: Live HPA and canary verification

**Files:**
- Create: `hack/verify-hpa.sh`, `hack/verify-canary.sh`
- Modify: `Makefile` targets `verify-hpa`, `verify-canary`, `load` (runs loadgen in-cluster with `LOAD_ARGS`)

**Interfaces:**
- Consumes: `deploy`, `deploy-canary`, `kind-load` (Task 3), `--keepalive` (Task 1).
- Produces: in-cluster loadgen invocation (`start_loadgen`) `kubectl -n $NAMESPACE run blitz-loadgen-<suffix> --image=$LOADGEN_IMAGE --image-pull-policy=Never --restart=Never -- --url http://$FULLNAME/api/v1/simulate ...`; scripts always delete their pod in a `trap`. `wait_pod_done` polls the pod phase, fails at once on `ErrImageNeverPull`, `ImagePullBackOff` and other start errors, and retries a failed poll until its timeout.

- [ ] **Step 1: Write the scripts with tunable expectations**
  - `verify-hpa.sh`: requires HPA mode (`kubectl get hpa $FULLNAME-stable` exists); first waits for a 1-replica baseline, so a leftover scale-out cannot pass the check; starts loadgen (`--rps 40 --duration ${LOAD_DURATION:-300s} --simulations 20000 --concurrency 32`, keep-alive on so the load saturates the baseline pod) detached; samples `currentReplicas|desiredReplicas|cpu%` every 5s (fixed `|` delimiter, so an empty field cannot shift the columns), PASS-1 when replicas `> ${MIN_SCALE_OUT:-1}` within `${SCALE_OUT_TIMEOUT:-240}`s; deletes the loadgen pod; PASS-2 when replicas return to `1` within `${SCALE_DOWN_TIMEOUT:-300}`s. Prints the replica timeline.
  - `verify-canary.sh`: expects the release already in canary mode — the `make verify-canary` target depends on `deploy-canary`, so the script runs no `helm upgrade` itself; waits for both rollouts and for exactly as many ready endpoints in the EndpointSlices of `svc/$FULLNAME` as the two Deployments' replicas; runs loadgen (`--rps 50 --duration ${LOAD_DURATION:-60s} --simulations 1000 --concurrency 16 --keepalive=false`) and waits for it with a timeout of the parsed duration (`duration_seconds`: `90s`, `2m`, `1m30s`, `1h`, `ms`) + 120s; parses the `v2-canary` percent from the report; PASS when within `[${CANARY_MIN_PCT:-6}, ${CANARY_MAX_PCT:-14}]` and errors are 0.
- [ ] **Step 2: RED** — `make verify-canary CANARY_MIN_PCT=40` → Expected: FAIL naming the measured share; `make verify-hpa MIN_SCALE_OUT=9` → Expected: FAIL at scale-out timeout (max is 5). Both leave no loadgen pod behind.
- [ ] **Step 3: GREEN** — `make verify-hpa` (depends on `deploy`) → PASS with timeline (scale-out > 1, back to 1); `make verify-canary` (depends on `deploy-canary`) → PASS with measured split; `make deploy` returns the release to HPA mode afterwards.
- [ ] **Step 4: Commit** `feat(kind): add live HPA scale-out and canary split verification`

### Task 5: GitHub Actions CI

**Files:**
- Create: `.github/workflows/ci.yaml`; delete `.github/workflows/.gitkeep`

**Interfaces:**
- Consumes: make targets from Tasks 2–3.
- Jobs (triggers: `pull_request`, `push` to `main`; `concurrency` cancels superseded runs of the same ref; `permissions: contents: read`; every job `timeout-minutes`):
  - `lint`: checkout, setup-go (`go-version-file: go.mod`), golangci-lint-action (`version: v2.15.0`), `make fmt-check vet`.
  - `test`: checkout, setup-go, `make test bench` (bench asserts `0 allocs/op` on `BenchmarkSimulateSingleIteration` — grep in the target).
  - `helm`: checkout, setup-helm `v3.22.2`, `make helm-lint helm-test helm-validate`.
  - `e2e` (`needs: [lint, test, helm]`, `env: TAG: ci`): checkout, setup-go, setup-helm, `go install sigs.k8s.io/kind@v0.33.0`, `make docker-build docker-size`, then `make kind-up kind-load deploy smoke`; `if: failure()` step dumps `kubectl --context kind-blitz get all,events -A`, `describe pods` and `logs -l app=blitz-engine --tail=100`.

- [ ] **Step 1: RED** — `actionlint` on an empty workflow skeleton with a deliberate wrong key → Expected: error reported (proves the linter runs on the file).
- [ ] **Step 2: Implement** the workflow.
- [ ] **Step 3: GREEN** — `actionlint .github/workflows/ci.yaml` → no output, exit 0. The real run happens on the PR (needs the user's OK to push).
- [ ] **Step 4: Commit** `ci: add GitHub Actions pipeline with Kind smoke test`

### Task 6: Documentation and full verification

**Files:**
- Modify: `SPEC.md` §2 (new `hack/` scripts, `Makefile`), §7 (loadgen stage), §8.1 (node image pin, metrics-server version, cluster name `blitz`, namespace `blitz`), §9 (Makefile target list, CI jobs), `README.md` + `README.pt-BR.md` (Makefile quick start for the Kind flow, prerequisites incl. Windows/Git Bash note, measured HPA timeline and canary split, status), `CLAUDE.md` §6 (`make check`, tools: kind, helm, make; pin kubeconform via `KUBECONFORM_VERSION`)

- [ ] **Step 1:** SPEC first, then both READMEs in sync, then CLAUDE.md.
- [ ] **Step 2:** Run the full CLAUDE.md §6 checklist plus `make check helm-validate docker-size` and `actionlint`. All green.
- [ ] **Step 3: Commit** `docs: document Kind, Makefile and CI workflow`

---

## As-built changes

Departures from the first draft of this plan, with the reason for each. The task text above already reflects them.

- **Smoke test in-cluster, not through `port-forward`.** A host-side `kubectl port-forward` bypasses the Service and the NetworkPolicy, pins every connection to one pod, and on Windows outlives `kill`. `hack/smoke.sh` runs its checks from a short-lived curl pod instead, and waits for terminating pods of the release first (they answer `/readyz` with 503 during their 3s drain).
- **`verify-canary.sh` does not run `helm upgrade`.** Deploying stays in the Makefile (`verify-canary: deploy-canary`), so the deploy flags live in one place (`HELM_DEPLOY`).
- **metrics-server through kustomize.** `deploy/kind/metrics-server/kustomization.yaml` applies the release manifest and the `--kubelet-insecure-tls` patch in one idempotent `kubectl apply -k`.
- **Explicit kube context.** Every cluster command passes `--context kind-$(CLUSTER)`; other contexts on the dev machine may point at real clusters.
- **Image-ID pod annotation.** Rebuilding an image under the same tag would leave `helm upgrade` with nothing to change; the `blitz-engine/image-id` annotation rolls the pods. `HELM_DEPLOY` reads the ID before calling helm, so a missing local image stops the deploy instead of deploying an empty annotation.
- **Size gate on uncompressed layers, strictly under 15 MB.** `docker image inspect .Size` counts compressed blobs too with the containerd store; `docker-size` sums `docker history` and fails at `>= 15000000` bytes. The engine measures 14,942,208 bytes, so the base images are pinned by digest: an upstream rebuild of a floating tag must not break the gate in an unrelated change.
- **Script robustness from review.** Object names come from `resolve_release` (`$FULLNAME`), not `$RELEASE`; durations are parsed with units; the HPA sampler uses a fixed delimiter; `wait_pod_done` fails fast on image and config errors and retries failed polls; listing errors are no longer masked by `grep -c ... || true`; `e2e` runs its steps sequentially under `make -j`; pod names are unique per run.
- **Measured on Kind (2026-12-19 re-run).** `verify-hpa`: 1 → 3 → 5 → 1 replicas. `verify-canary`: 9.15% `v2-canary` over 3015 requests, 0 errors (the READMEs keep the 2026-12-18 baseline run: 90.22% `v1-stable` / 9.78% `v2-canary`, 0 errors, p50 1.8 ms).
