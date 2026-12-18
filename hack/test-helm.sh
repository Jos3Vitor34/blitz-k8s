#!/bin/sh
# Render tests for the blitz-engine Helm chart (SPEC.md section 8.2).
#
# Requires `helm` on PATH. On a machine without Helm, run it in a container:
#   MSYS_NO_PATHCONV=1 docker run --rm -v "$(pwd -W):/src:ro" -w /src \
#     --entrypoint sh alpine/helm:3.22.2 hack/test-helm.sh
#
# Usage: hack/test-helm.sh [test_name ...]   (default: every test)
set -eu

CHART=deploy/helm/blitz-engine
RELEASE=blitz-engine

fail() {
	echo "FAIL ${CURRENT_TEST:-?}: $*" >&2
	exit 1
}

# lf strips carriage returns: on Windows checkouts (core.autocrlf) the templates
# carry CRLF line endings, which Helm passes through to the rendered output.
lf() {
	printf '%s\n' "$1" | tr -d '\r'
}

# render [helm args...] prints every manifest of the chart.
render() {
	out=$(helm template "$RELEASE" "$CHART" "$@") || fail "helm template $*"
	lf "$out"
}

# show <template file> [helm args...] prints a single template.
show() {
	tpl=$1
	shift
	out=$(helm template "$RELEASE" "$CHART" --show-only "templates/$tpl" "$@") || fail "helm template --show-only $tpl $*"
	lf "$out"
}

assert_contains() {
	printf '%s\n' "$1" | grep -qF -- "$2" || fail "$3: expected to find '$2'"
}

assert_not_contains() {
	if printf '%s\n' "$1" | grep -qF -- "$2"; then
		fail "$3: did not expect '$2'"
	fi
}

# block <text> <key> prints the lines nested under the first line ending in "<key>:".
block() {
	printf '%s\n' "$1" | awk -v key="$2:" '
		found && match($0, /^ */) && RLENGTH <= indent { exit }
		found { print }
		!found && $0 ~ ("^ *" key "$") { found = 1; match($0, /^ */); indent = RLENGTH }
	'
}

# ---------------------------------------------------------------------------
# Task 1: chart skeleton, stable Deployment, Service
# ---------------------------------------------------------------------------

test_lint() {
	helm lint "$CHART" --strict >/dev/null || fail "helm lint --strict"
	helm lint "$CHART" --strict --set canary.enabled=true --set autoscaling.enabled=false >/dev/null ||
		fail "helm lint --strict (canary profile)"
}

test_stable_deployment() {
	out=$(show deployment-stable.yaml)
	for want in \
		"kind: Deployment" \
		"name: blitz-engine-stable" \
		'image: "blitz-engine:dev"' \
		"imagePullPolicy: IfNotPresent" \
		"name: APP_VERSION" \
		'value: "v1-stable"' \
		"version: stable" \
		"containerPort: 8080" \
		"name: http" \
		"path: /healthz" \
		"path: /readyz" \
		"terminationGracePeriodSeconds: 30" \
		"automountServiceAccountToken: false" \
		"runAsNonRoot: true" \
		"runAsUser: 65532" \
		"readOnlyRootFilesystem: true" \
		"allowPrivilegeEscalation: false" \
		"- ALL" \
		"type: RuntimeDefault" \
		"cpu: 100m" \
		"memory: 64Mi" \
		"cpu: 500m" \
		"memory: 128Mi"; do
		assert_contains "$out" "$want" "stable deployment"
	done
	assert_contains "$(block "$out" requests)" "cpu: 100m" "requests"
	assert_contains "$(block "$out" requests)" "memory: 64Mi" "requests"
	assert_contains "$(block "$out" limits)" "cpu: 500m" "limits"
	assert_contains "$(block "$out" limits)" "memory: 128Mi" "limits"
}

test_service() {
	out=$(show service.yaml)
	for want in "kind: Service" "name: blitz-engine" "type: ClusterIP" "port: 80" "targetPort: http" "name: http"; do
		assert_contains "$out" "$want" "service"
	done
	sel=$(block "$out" selector)
	assert_contains "$sel" "app: blitz-engine" "service selector"
	assert_contains "$sel" "app.kubernetes.io/instance: blitz-engine" "service selector"
	assert_not_contains "$sel" " version: " "service selector must span both tracks"
}

test_release_isolation() {
	out=$(helm template other "$CHART") || fail "helm template other"
	out=$(lf "$out")
	assert_contains "$out" "name: other-blitz-engine-stable" "release-prefixed name"
	assert_contains "$out" "app.kubernetes.io/instance: other" "release instance label"
	assert_not_contains "$out" "app.kubernetes.io/instance: blitz-engine" "no foreign instance label"
}

# ---------------------------------------------------------------------------
# Task 2: canary track and HPA v2 mode switching
# ---------------------------------------------------------------------------

CANARY="--set canary.enabled=true --set autoscaling.enabled=false"

test_hpa_mode_omits_stable_replicas() {
	# An HPA owns the count: a fixed replicas field would reset it on every upgrade.
	assert_not_contains "$(show deployment-stable.yaml)" "replicas:" "stable deployment in HPA mode"
	assert_not_contains "$(render)" "name: blitz-engine-canary" "canary is off by default"
}

test_hpa() {
	out=$(show hpa.yaml)
	for want in \
		"apiVersion: autoscaling/v2" \
		"kind: HorizontalPodAutoscaler" \
		"kind: Deployment" \
		"name: blitz-engine-stable" \
		"minReplicas: 1" \
		"maxReplicas: 5" \
		"name: cpu" \
		"type: Utilization" \
		"averageUtilization: 60"; do
		assert_contains "$out" "$want" "hpa"
	done
	up=$(block "$out" scaleUp)
	for want in "stabilizationWindowSeconds: 0" "type: Pods" "value: 2" "periodSeconds: 15"; do
		assert_contains "$up" "$want" "hpa scaleUp"
	done
	assert_contains "$(block "$out" scaleDown)" "stabilizationWindowSeconds: 60" "hpa scaleDown"
}

test_canary_profile() {
	# shellcheck disable=SC2086 # word splitting of $CANARY is intended
	stable=$(show deployment-stable.yaml $CANARY)
	assert_contains "$stable" "replicas: 9" "stable replicas in canary mode"
	assert_contains "$stable" 'value: "v1-stable"' "stable APP_VERSION"
	# shellcheck disable=SC2086
	canary=$(show deployment-canary.yaml $CANARY)
	for want in "name: blitz-engine-canary" "replicas: 1" 'value: "v2-canary"' "version: canary" 'image: "blitz-engine:dev"'; do
		assert_contains "$canary" "$want" "canary deployment"
	done
	# shellcheck disable=SC2086
	assert_not_contains "$(render $CANARY)" "kind: HorizontalPodAutoscaler" "no HPA in canary mode"
}

test_canary_wins_over_autoscaling() {
	# Forgetting autoscaling.enabled=false must still give a fixed 90/10 split.
	assert_not_contains "$(render --set canary.enabled=true)" "kind: HorizontalPodAutoscaler" "HPA with canary on"
	assert_contains "$(show deployment-stable.yaml --set canary.enabled=true)" "replicas: 9" "stable replicas"
}

test_selectors_split_by_track() {
	# shellcheck disable=SC2086
	stable=$(block "$(show deployment-stable.yaml $CANARY)" matchLabels)
	# shellcheck disable=SC2086
	canary=$(block "$(show deployment-canary.yaml $CANARY)" matchLabels)
	assert_contains "$stable" "version: stable" "stable selector"
	assert_not_contains "$stable" "version: canary" "stable selector"
	assert_contains "$canary" "version: canary" "canary selector"
	assert_not_contains "$canary" "version: stable" "canary selector"
}

test_static_replicas() {
	assert_contains "$(show deployment-stable.yaml --set autoscaling.enabled=false)" "replicas: 1" "static stable replicas"
	assert_not_contains "$(render --set autoscaling.enabled=false)" "kind: HorizontalPodAutoscaler" "HPA disabled"
}

test_canary_image_tag() {
	args="--set canary.enabled=true --set canary.imageTag=v2"
	# shellcheck disable=SC2086
	assert_contains "$(show deployment-canary.yaml $args)" 'image: "blitz-engine:v2"' "canary image override"
	# shellcheck disable=SC2086
	assert_contains "$(show deployment-stable.yaml $args)" 'image: "blitz-engine:dev"' "stable image unchanged"
}

# ---------------------------------------------------------------------------
# Task 3: PodDisruptionBudget, NetworkPolicy, ServiceMonitor
# ---------------------------------------------------------------------------

test_pdb() {
	out=$(show pdb.yaml)
	for want in "apiVersion: policy/v1" "kind: PodDisruptionBudget" "minAvailable: 1"; do
		assert_contains "$out" "$want" "pdb"
	done
	sel=$(block "$out" matchLabels)
	assert_contains "$sel" "app: blitz-engine" "pdb selector"
	assert_not_contains "$sel" " version: " "pdb covers both tracks"
}

test_network_policy() {
	out=$(show networkpolicy.yaml)
	for want in "apiVersion: networking.k8s.io/v1" "kind: NetworkPolicy" "- Ingress" "- Egress" "port: 8080" "protocol: TCP" "egress: []"; do
		assert_contains "$out" "$want" "networkpolicy"
	done
	assert_contains "$(block "$out" podSelector)" "app: blitz-engine" "networkpolicy podSelector"
	assert_not_contains "$out" "from:" "ingress on 8080 is open to any source (app traffic and Prometheus)"
}

test_service_monitor() {
	assert_not_contains "$(render)" "kind: ServiceMonitor" "ServiceMonitor off by default"
	out=$(show servicemonitor.yaml --set serviceMonitor.enabled=true)
	for want in "apiVersion: monitoring.coreos.com/v1" "kind: ServiceMonitor" "port: http" "path: /metrics" "interval: 15s"; do
		assert_contains "$out" "$want" "servicemonitor"
	done
	assert_contains "$(block "$out" matchLabels)" "app.kubernetes.io/instance: blitz-engine" "servicemonitor selector"
}

TESTS="test_lint test_stable_deployment test_service test_release_isolation
test_hpa_mode_omits_stable_replicas test_hpa test_canary_profile test_canary_wins_over_autoscaling
test_selectors_split_by_track test_static_replicas test_canary_image_tag
test_pdb test_network_policy test_service_monitor"

if [ "$#" -gt 0 ]; then
	TESTS="$*"
fi

for t in $TESTS; do
	CURRENT_TEST=$t
	"$t"
	echo "PASS $t"
done
echo "OK: all Helm render tests passed"
