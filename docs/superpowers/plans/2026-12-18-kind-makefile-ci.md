# Kind Cluster, Makefile & CI Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A local multi-node Kind cluster with metrics-server, a `Makefile` that drives build → test → image → cluster → deploy → smoke/HPA/canary checks, and a GitHub Actions pipeline that runs lint, race tests, Helm checks, the image-size gate and a Kind smoke test.

**Architecture:** The `Makefile` stays thin: single-command targets inline, multi-step flows in `hack/*.sh` (POSIX `sh`, `set -eu`, cleanup via `trap`). CI calls the same `make` targets, so the Makefile is exercised on every PR. In-cluster load (HPA and canary checks) runs `blitz-loadgen` as a pod from a second image built off the same Dockerfile (`--target loadgen`), because `kubectl port-forward` pins every connection to one pod.

**Tech Stack:** Kind v0.33.0 (`kindest/node:v1.37.0`), metrics-server v0.9.2, Helm v3.22.2, kubeconform v0.8.0, GNU make, GitHub Actions (`actions/checkout` v7.0.1, `actions/setup-go` v7.1.0, `golangci/golangci-lint-action` v9.3.0 with golangci-lint v2.15.0, `azure/setup-helm` v5.1.0), Go 1.27.

**Spec:** `SPEC.md` §6 (loadgen), §7 (image), §8.1 (Kind), §9 (Makefile & CI), §11 acceptance criteria 4, 6, 7, 8; `CLAUDE.md` §6 and §8.3.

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
2. **A failing smoke/verify script leaves a stray `kubectl port-forward` or loadgen pod behind** — the next run then fails on a busy port or an existing pod name. Test: `make smoke` with no release deployed exits non-zero within its timeout, and afterwards no `port-forward` process and no `blitz-loadgen-*` pod remain (Task 3, Task 4).
3. **Canary share measured while canary pods are still rolling out or not ready** — the split would read far from 10% and the check would flap. Test: `verify-canary.sh` waits for both Deployments' rollouts and for 10 ready endpoints before load (Task 4).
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
- Modify: `Dockerfile` (builder also compiles `/out/blitz-loadgen`; new stage `loadgen` on `gcr.io/distroless/static-debian12:nonroot`, `USER 65532:65532`, `ENTRYPOINT ["/blitz-loadgen"]`, placed **before** the final engine stage so a plain `docker build` still yields the engine)
- Modify: `.dockerignore` only if the build needs it (it should not)

**Interfaces:**
- Produces make targets: `help` (default; lists `##`-documented targets), `fmt` (`gofmt -s -w .`), `fmt-check` (fails listing files when `gofmt -s -l .` is non-empty), `vet`, `lint`, `test` (`go test -race -cover ./...`), `test-docker` (same in `golang:$(GO_VERSION)` container), `bench` (runs the simulator benchmarks and fails unless the `BenchmarkSimulateSingleIteration` line reports `0 allocs/op`), `build` (both binaries to `bin/`), `helm-lint`, `helm-test` (`sh hack/test-helm.sh`), `helm-validate` (render default/canary/ServiceMonitor profiles → `ghcr.io/yannh/kubeconform:$(KUBECONFORM_VERSION)` with the CRDs-catalog schema location), `docker-build` (`$(IMAGE):$(TAG)` and `$(LOADGEN_IMAGE):$(TAG)` via `--target loadgen`), `docker-size` (fails when `docker image inspect -f '{{.Size}}' $(IMAGE):$(TAG)` > `$(IMAGE_SIZE_LIMIT)`, prints size in MB either way), `check` (fmt-check + vet + lint + test + helm-lint + helm-test).

- [ ] **Step 1: RED** — `make help` → Expected: `No targets specified and no makefile found`. `make docker-size IMAGE_SIZE_LIMIT=1000` must later FAIL (gate can fail).
- [ ] **Step 2: Implement** `Makefile` (`.PHONY` all targets, `SHELL := sh`, `.DEFAULT_GOAL := help`) and the Dockerfile `loadgen` stage.
- [ ] **Step 3: GREEN** — `make help` lists every target; `make vet lint helm-test helm-validate` pass; `make docker-build docker-size` passes with size `< 15 MB`; `make docker-size IMAGE_SIZE_LIMIT=1000` exits non-zero; `docker run --rm blitz-loadgen:dev --help` prints the flag list including `-keepalive`; `docker build .` (no target) still produces the engine (`docker run` → `/healthz` 200).
- [ ] **Step 4: Commit** `build: add Makefile and loadgen image target`

### Task 3: Kind cluster, metrics-server, deploy and smoke test

**Files:**
- Create: `deploy/kind/cluster-config.yaml` (name-less; `kind: Cluster`, `apiVersion: kind.x-k8s.io/v1alpha4`, nodes `control-plane`, `worker`, `worker`, each `image: kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5`); delete `deploy/kind/.gitkeep`
- Create: `hack/kind-up.sh` (create cluster `$CLUSTER` unless `kind get clusters` lists it; apply `https://github.com/kubernetes-sigs/metrics-server/releases/download/v0.9.2/components.yaml`; add `--kubelet-insecure-tls` via JSON patch only if absent; `kubectl -n kube-system rollout status deploy/metrics-server --timeout=180s`)
- Create: `hack/smoke.sh` (`kubectl port-forward svc/$RELEASE 18080:80` in background, `trap` kills it; waits up to 30s for the port; asserts `/healthz` 200 + `"status":"ok"`, `/readyz` 200, `/metrics` contains `blitz_http_requests_total`, `POST /api/v1/simulate` with `{"simulations":1000,"seed":42}` → 200, header `X-App-Version` present, 32 `"team_id"` entries; prints `SMOKE OK`)
- Modify: `Makefile` targets `kind-up`, `kind-down`, `kind-load` (`kind load docker-image $(IMAGE):$(TAG) $(LOADGEN_IMAGE):$(TAG) --name $(CLUSTER)`), `deploy` (`helm upgrade --install $(RELEASE) $(CHART) -n $(NAMESPACE) --create-namespace --set image.tag=$(TAG) --set image.pullPolicy=Never --wait --timeout 3m`), `deploy-canary` (same + `--set canary.enabled=true --set autoscaling.enabled=false`), `smoke`, `e2e` (`docker-build kind-up kind-load deploy smoke`)

**Interfaces:**
- Consumes: `docker-build`, variables from Global Constraints.
- Produces: a running release `$(RELEASE)` in namespace `$(NAMESPACE)` of cluster `$(CLUSTER)`; `hack/smoke.sh` env contract `NAMESPACE`, `RELEASE`, `LOCAL_PORT` (default `18080`).

- [ ] **Step 1: RED** — `make kind-up` then `make smoke` before any deploy → Expected: FAIL within ~30s (`service "blitz-engine" not found`), no leftover port-forward (`ps | grep port-forward` empty).
- [ ] **Step 2: Implement** the config, scripts and targets.
- [ ] **Step 3: GREEN** — `make kind-up` (twice: second run reports the cluster exists and exits 0), `kubectl get nodes` shows 3 `Ready` nodes, `kubectl top nodes` returns data within 2 min, `make docker-build kind-load deploy smoke` → `SMOKE OK`.
- [ ] **Step 4: Commit** `feat(kind): add Kind cluster, metrics-server bootstrap and smoke test`

### Task 4: Live HPA and canary verification

**Files:**
- Create: `hack/verify-hpa.sh`, `hack/verify-canary.sh`
- Modify: `Makefile` targets `verify-hpa`, `verify-canary`, `load` (runs loadgen in-cluster with `LOAD_ARGS`)

**Interfaces:**
- Consumes: `deploy`, `deploy-canary`, `kind-load` (Task 3), `--keepalive` (Task 1).
- Produces: in-cluster loadgen invocation `kubectl -n $NAMESPACE run blitz-loadgen-<suffix> --image=$LOADGEN_IMAGE:$TAG --image-pull-policy=Never --restart=Never -- --url http://$RELEASE/api/v1/simulate ...`; scripts always delete their pod in a `trap`.

- [ ] **Step 1: Write the scripts with tunable expectations**
  - `verify-hpa.sh`: requires HPA mode (`kubectl get hpa $RELEASE-stable` exists); starts loadgen (`--rps 40 --duration ${LOAD_DURATION:-180s} --simulations 20000 --concurrency 32`) detached; polls `.status.currentReplicas` every 5s, PASS-1 when `> ${MIN_SCALE_OUT:-1}` within `${SCALE_OUT_TIMEOUT:-240}`s; deletes the loadgen pod; PASS-2 when replicas return to `1` within `${SCALE_DOWN_TIMEOUT:-300}`s. Prints the replica timeline.
  - `verify-canary.sh`: runs `make`-independent `helm upgrade` in canary mode, waits for both rollouts and for 10 ready endpoints in the EndpointSlices of `svc/$RELEASE`; runs loadgen attached (`--rps 50 --duration 60s --simulations 1000 --concurrency 16 --keepalive=false`); parses the `v2-canary` percent from the report; PASS when within `[${CANARY_MIN_PCT:-6}, ${CANARY_MAX_PCT:-14}]` and errors are 0.
- [ ] **Step 2: RED** — `make verify-canary CANARY_MIN_PCT=40` → Expected: FAIL naming the measured share; `make verify-hpa MIN_SCALE_OUT=9` → Expected: FAIL at scale-out timeout (max is 5). Both leave no loadgen pod behind.
- [ ] **Step 3: GREEN** — `make deploy verify-hpa` → PASS with timeline (scale-out > 1, back to 1); `make verify-canary` → PASS with measured split; `make deploy` returns the release to HPA mode afterwards.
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
  - `e2e` (`needs: [lint, test, helm]`): checkout, setup-go, setup-helm, `go install sigs.k8s.io/kind@v0.33.0`, `make docker-build docker-size e2e TAG=ci`; `if: failure()` step dumps `kubectl get all,events -A` and `kubectl -n blitz logs -l app=blitz-engine --tail=100`.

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
