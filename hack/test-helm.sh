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

# render [helm args...] prints every manifest of the chart.
render() {
	helm template "$RELEASE" "$CHART" "$@" || fail "helm template $*"
}

# show <template file> [helm args...] prints a single template.
show() {
	tpl=$1
	shift
	helm template "$RELEASE" "$CHART" --show-only "templates/$tpl" "$@" || fail "helm template --show-only $tpl $*"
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
	assert_contains "$out" "name: other-blitz-engine-stable" "release-prefixed name"
	assert_contains "$out" "app.kubernetes.io/instance: other" "release instance label"
	assert_not_contains "$out" "app.kubernetes.io/instance: blitz-engine" "no foreign instance label"
}

TESTS="test_lint test_stable_deployment test_service test_release_isolation"

if [ "$#" -gt 0 ]; then
	TESTS="$*"
fi

for t in $TESTS; do
	CURRENT_TEST=$t
	"$t"
	echo "PASS $t"
done
echo "OK: all Helm render tests passed"
