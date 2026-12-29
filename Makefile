# blitz-k8s automation: build, test, image, Kind cluster, Helm deploy and live checks.
# Run `make` (or `make help`) for the target list. On Windows, run make from Git Bash.

SHELL := sh
.DEFAULT_GOAL := help

# Stop Git Bash from rewriting container paths such as /src in docker arguments.
export MSYS_NO_PATHCONV := 1

CLUSTER             ?= blitz
NAMESPACE           ?= blitz
RELEASE             ?= blitz-engine
CHART               := deploy/helm/blitz-engine
IMAGE               ?= blitz-engine
LOADGEN_IMAGE       ?= blitz-loadgen
TAG                 ?= dev
GO_VERSION          ?= 1.27.5
KUBECONFORM_VERSION ?= v0.8.0
GOVULNCHECK_VERSION ?= v1.11.0
# kube-prometheus-stack chart (Prometheus Operator, Prometheus, Grafana).
KPS_VERSION         ?= 96.13.1
# SPEC.md section 7: the engine image must stay under 15 MB.
IMAGE_SIZE_LIMIT    ?= 15000000
# SPEC.md section 9: minimum total statement coverage, in percent.
COVERAGE_MIN        ?= 80
# Cluster targets always name the Kind context, never the current one.
KUBE_CONTEXT        := kind-$(CLUSTER)
# The image-id annotation changes whenever the local image is rebuilt under the
# same tag, so `helm upgrade` rolls the pods instead of keeping the old build.
# The image ID is read first: a failed command substitution inside an argument
# does not stop sh, and would deploy with an empty annotation.
# When the cluster has the Prometheus Operator (make monitoring-up), the release
# is always deployed with its ServiceMonitor and dashboard, so changing the
# release mode never drops the monitoring.
# Extra helm flags may be appended after $(HELM_DEPLOY).
HELM_DEPLOY         := img_id="$$(docker image inspect -f '{{.Id}}' $(IMAGE):$(TAG))" && \
	operator="$$(kubectl --context $(KUBE_CONTEXT) get crd servicemonitors.monitoring.coreos.com --ignore-not-found -o name)" && \
	helm upgrade --install $(RELEASE) $(CHART) --kube-context $(KUBE_CONTEXT) \
	--namespace $(NAMESPACE) --create-namespace \
	--set image.repository=$(IMAGE) --set image.tag=$(TAG) --set image.pullPolicy=Never \
	--set-string "podAnnotations.blitz-engine/image-id=$$img_id" \
	$${operator:+--set serviceMonitor.enabled=true --set serviceMonitor.interval=5s --set grafanaDashboard.enabled=true} \
	--wait --timeout 3m

KUBECONFORM_CRD_SCHEMAS := https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json

# -race needs cgo and gcc, which the Windows dev machine lacks: run it in Docker there.
ifeq ($(OS),Windows_NT)
EXE         := .exe
TEST_TARGET ?= test-docker
else
EXE         :=
TEST_TARGET ?= test
endif

.PHONY: help
help: ## List the available targets
	@awk 'BEGIN { FS = ":.*## " } /^[a-zA-Z0-9_-]+:.*## / { printf "  %-17s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

##@ Go

.PHONY: fmt
fmt: ## Format Go sources (gofmt -s -w)
	gofmt -s -w .

.PHONY: fmt-check
fmt-check: ## Fail when any Go file is not gofmt-formatted
	@files="$$(gofmt -s -l .)"; \
	if [ -n "$$files" ]; then echo "gofmt needed on:"; echo "$$files"; exit 1; fi; \
	echo "gofmt: ok"

.PHONY: vet
vet: ## Run go vet
	go vet ./...

.PHONY: lint
lint: ## Run golangci-lint
	golangci-lint run ./...

.PHONY: vuln
vuln: ## Fail when the code reaches a known Go vulnerability (needs network)
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

.PHONY: test
test: ## Run unit tests with the race detector and the coverage gate (needs cgo)
	COVERAGE_MIN=$(COVERAGE_MIN) sh hack/test.sh

.PHONY: test-docker
test-docker: ## Run the race tests inside a golang container (for hosts without gcc)
	docker run --rm -v "$(CURDIR):/src:ro" -w /src -e GOFLAGS=-buildvcs=false -e COVERAGE_MIN=$(COVERAGE_MIN) \
		golang:$(GO_VERSION) sh hack/test.sh

.PHONY: bench
bench: ## Run simulator benchmarks and require 0 allocs/op per iteration
	@out="$$(go test -run '^$$' -bench . -benchmem ./internal/simulator/...)" || { echo "$$out"; exit 1; }; \
	echo "$$out"; \
	echo "$$out" | grep '^BenchmarkSimulateSingleIteration' | grep -q ' 0 allocs/op' || \
		{ echo "BenchmarkSimulateSingleIteration must report 0 allocs/op"; exit 1; }

.PHONY: build
build: ## Build blitz-engine and blitz-loadgen into bin/
	go build -trimpath -o bin/blitz-engine$(EXE) ./cmd/server
	go build -trimpath -o bin/blitz-loadgen$(EXE) ./cmd/loadgen

.PHONY: check
check: fmt-check vet lint $(TEST_TARGET) helm-lint helm-test ## Run every static check and test
	@echo "check: all green"

##@ Helm

.PHONY: helm-lint
helm-lint: ## Lint the chart in the HPA, Canary and monitoring profiles
	helm lint $(CHART) --strict
	helm lint $(CHART) --strict --set canary.enabled=true --set autoscaling.enabled=false
	helm lint $(CHART) --strict --set serviceMonitor.enabled=true --set grafanaDashboard.enabled=true

.PHONY: helm-test
helm-test: ## Run the chart render tests
	sh hack/test-helm.sh

.PHONY: helm-validate
helm-validate: ## Validate rendered manifests with kubeconform (default, canary, monitoring)
	@# Render before piping: sh has no pipefail, so a failed render would
	@# otherwise reach kubeconform as empty input and "validate" 0 resources.
	@for profile in "" "--set canary.enabled=true --set autoscaling.enabled=false" "--set serviceMonitor.enabled=true --set grafanaDashboard.enabled=true"; do \
		echo "kubeconform profile: $${profile:-default}"; \
		manifests="$$(helm template $(RELEASE) $(CHART) $$profile)" || exit 1; \
		[ -n "$$manifests" ] || { echo "helm template rendered nothing"; exit 1; }; \
		printf '%s\n' "$$manifests" | \
			docker run --rm -i ghcr.io/yannh/kubeconform:$(KUBECONFORM_VERSION) -strict -summary \
				-schema-location default -schema-location '$(KUBECONFORM_CRD_SCHEMAS)' - || exit 1; \
	done

##@ Images

.PHONY: docker-build
docker-build: ## Build the engine and loadgen images ($(IMAGE):$(TAG), $(LOADGEN_IMAGE):$(TAG))
	docker build -t $(IMAGE):$(TAG) .
	docker build --target loadgen -t $(LOADGEN_IMAGE):$(TAG) .

.PHONY: docker-size
docker-size: ## Fail when the engine image reaches IMAGE_SIZE_LIMIT bytes (15 MB)
	@# Sum the uncompressed layer sizes: with the containerd image store,
	@# `docker image inspect .Size` also counts the compressed blobs kept on disk.
	@sizes="$$(docker history --human=false --format '{{.Size}}' $(IMAGE):$(TAG))" || exit 1; \
	size="$$(printf '%s\n' "$$sizes" | awk '{ s += $$1 } END { printf "%d", s }')"; \
	mb="$$(awk -v s="$$size" 'BEGIN { printf "%.2f", s / 1000000 }')"; \
	if [ "$$size" -ge "$(IMAGE_SIZE_LIMIT)" ]; then \
		echo "$(IMAGE):$(TAG) is $$mb MB ($$size bytes), not under the $(IMAGE_SIZE_LIMIT)-byte limit"; exit 1; \
	fi; \
	echo "$(IMAGE):$(TAG) is $$mb MB ($$size bytes), under the $(IMAGE_SIZE_LIMIT)-byte limit"

##@ Kind cluster

.PHONY: kind-up
kind-up: ## Create the Kind cluster (1 control-plane + 2 workers) with metrics-server
	CLUSTER=$(CLUSTER) sh hack/kind-up.sh

.PHONY: kind-down
kind-down: ## Delete the Kind cluster
	kind delete cluster --name $(CLUSTER)

.PHONY: kind-load
kind-load: ## Load the engine and loadgen images into the Kind nodes
	kind load docker-image $(IMAGE):$(TAG) $(LOADGEN_IMAGE):$(TAG) --name $(CLUSTER)

.PHONY: deploy
deploy: ## Install or upgrade the release in HPA mode
	$(HELM_DEPLOY)

.PHONY: deploy-canary
deploy-canary: ## Install or upgrade the release in Canary 90/10 mode
	$(HELM_DEPLOY) --set canary.enabled=true --set autoscaling.enabled=false

.PHONY: smoke
smoke: ## Smoke-test the deployed release through its Service
	KUBE_CONTEXT=$(KUBE_CONTEXT) NAMESPACE=$(NAMESPACE) RELEASE=$(RELEASE) sh hack/smoke.sh

# The steps depend on each other, so they run in order even under `make -j`.
.PHONY: e2e
e2e: ## Build, create the cluster, deploy and smoke-test
	$(MAKE) docker-build
	$(MAKE) kind-up
	$(MAKE) kind-load
	$(MAKE) deploy
	$(MAKE) smoke

##@ Monitoring

.PHONY: monitoring-up
monitoring-up: ## Install Prometheus and Grafana (kube-prometheus-stack) in the Kind cluster
	helm upgrade --install monitoring oci://ghcr.io/prometheus-community/charts/kube-prometheus-stack \
		--version $(KPS_VERSION) --kube-context $(KUBE_CONTEXT) \
		--namespace monitoring --create-namespace \
		-f deploy/kind/monitoring/values.yaml --wait --timeout 5m

.PHONY: grafana
grafana: ## Open Grafana on http://localhost:3000 (read-only, no login; Ctrl+C to stop)
	@echo "Grafana: http://localhost:3000"
	kubectl --context $(KUBE_CONTEXT) -n monitoring port-forward svc/monitoring-grafana 3000:80

# The steps depend on each other, so they run in order even under `make -j`.
.PHONY: demo
demo: ## Everything in one command: images, cluster, Prometheus, Grafana and the release
	$(MAKE) docker-build
	$(MAKE) kind-up
	$(MAKE) kind-load
	$(MAKE) monitoring-up
	$(MAKE) deploy
	$(MAKE) verify-monitoring
	@echo
	@echo "Next: 'make grafana' in one terminal, then 'make verify-hpa' or 'make verify-canary' in another."

##@ Live checks

CLUSTER_ENV := KUBE_CONTEXT=$(KUBE_CONTEXT) NAMESPACE=$(NAMESPACE) RELEASE=$(RELEASE) \
	LOADGEN_IMAGE=$(LOADGEN_IMAGE):$(TAG)
LOAD_ARGS   ?= --rps 50 --duration 30s

.PHONY: load
load: ## Run blitz-loadgen in-cluster against the release (LOAD_ARGS="--rps 40 --duration 2m")
	$(CLUSTER_ENV) sh hack/load.sh $(LOAD_ARGS)

.PHONY: verify-hpa
verify-hpa: deploy ## Switch to HPA mode and verify scale-out under load and scale-down after
	$(CLUSTER_ENV) sh hack/verify-hpa.sh

.PHONY: verify-canary
verify-canary: deploy-canary ## Switch to Canary mode and verify the ~90/10 traffic split
	$(CLUSTER_ENV) sh hack/verify-canary.sh

.PHONY: verify-monitoring
verify-monitoring: ## Verify that Prometheus scrapes the release and Grafana serves the dashboard
	$(CLUSTER_ENV) sh hack/verify-monitoring.sh
