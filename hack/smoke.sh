#!/bin/sh
# Smoke test for a deployed blitz-engine release (SPEC.md section 9):
# /healthz, /readyz, POST /api/v1/simulate and /metrics through the Service.
#
# The checks run inside the cluster from a short-lived curl pod, so they go
# through the Service and the NetworkPolicy like real traffic, and nothing runs
# in the background on the host (a host-side port-forward bypasses both and,
# on Windows, outlives `kill`).
#
# Env: KUBE_CONTEXT (default kind-blitz), NAMESPACE (blitz), RELEASE (blitz-engine),
#      SMOKE_TIMEOUT seconds (120), CURL_IMAGE.
set -eu

# Keep Git Bash from rewriting "/healthz"-style strings passed to kubectl.exe.
export MSYS_NO_PATHCONV=1

KUBE_CONTEXT=${KUBE_CONTEXT:-kind-blitz}
NAMESPACE=${NAMESPACE:-blitz}
RELEASE=${RELEASE:-blitz-engine}
SMOKE_TIMEOUT=${SMOKE_TIMEOUT:-120}
CURL_IMAGE=${CURL_IMAGE:-curlimages/curl:8.24.0}
POD="blitz-smoke-$(date +%s)"

kctl() {
	kubectl --context "$KUBE_CONTEXT" -n "$NAMESPACE" "$@"
}

cleanup() {
	kctl delete pod "$POD" --ignore-not-found --wait=false >/dev/null 2>&1 || true
}
trap cleanup EXIT
trap 'exit 130' INT TERM

fail() {
	echo "SMOKE FAIL: $*" >&2
	exit 1
}

# Runs inside the curl pod. Every request has a time limit, so a stuck
# connection fails the check instead of hanging it.
CHECKS=$(
	cat <<'SCRIPT'
set -u
base="http://$RELEASE"
tmp=$(mktemp -d)

fail() {
	echo "SMOKE FAIL: $*"
	exit 1
}

# request <method> <path> [json body]: sets $status, writes $tmp/body and $tmp/headers.
request() {
	if [ "$#" -ge 3 ]; then
		status=$(curl -s -m 10 -X "$1" -H 'Content-Type: application/json' --data "$3" \
			-o "$tmp/body" -D "$tmp/headers" -w '%{http_code}' "$base$2") || fail "$1 $2: request failed"
	else
		status=$(curl -s -m 10 -X "$1" -o "$tmp/body" -D "$tmp/headers" -w '%{http_code}' "$base$2") ||
			fail "$1 $2: request failed"
	fi
}

expect() {
	[ "$status" = "$1" ] || fail "$2: HTTP $status, want $1: $(head -c 300 "$tmp/body")"
	grep -qF -- "$3" "$tmp/body" || fail "$2: body lacks '$3': $(head -c 300 "$tmp/body")"
	echo "ok  $2"
}

request GET /healthz
expect 200 "GET /healthz" '"status":"ok"'

request GET /readyz
expect 200 "GET /readyz" '"status":"ready"'

request POST /api/v1/simulate '{"simulations":1000,"seed":42}'
expect 200 "POST /api/v1/simulate" '"results"'
version=$(tr -d '\r' <"$tmp/headers" | awk 'tolower($1) == "x-app-version:" { print $2 }')
[ -n "$version" ] || fail "POST /api/v1/simulate: no X-App-Version header"
teams=$(grep -o '"team_id"' "$tmp/body" | wc -l | tr -d ' ')
[ "$teams" = 32 ] || fail "POST /api/v1/simulate: $teams teams in results, want 32"
echo "ok  POST /api/v1/simulate returned 32 teams from $version"

# After the requests above, so the request counter has samples to expose.
request GET /metrics
expect 200 "GET /metrics" "blitz_http_requests_total"
SCRIPT
)

kctl get service "$RELEASE" >/dev/null || fail "service $NAMESPACE/$RELEASE not found in context $KUBE_CONTEXT"

kctl run "$POD" --image="$CURL_IMAGE" --restart=Never --env="RELEASE=$RELEASE" \
	--command -- sh -c "$CHECKS" >/dev/null

phase=""
waited=0
while :; do
	phase=$(kctl get pod "$POD" -o jsonpath='{.status.phase}')
	case "$phase" in
	Succeeded | Failed) break ;;
	esac
	[ "$waited" -lt "$SMOKE_TIMEOUT" ] || fail "smoke pod still $phase after ${SMOKE_TIMEOUT}s"
	sleep 2
	waited=$((waited + 2))
done

kctl logs "$POD"
[ "$phase" = Succeeded ] || fail "smoke checks failed (pod $phase)"
echo "SMOKE OK"
