#!/bin/sh
# Live check for SPEC.md acceptance criterion 7: with the release in Canary
# 90/10 mode (`make deploy-canary`), blitz-loadgen sees ~10% v2-canary responses.
# Load runs in-cluster with --keepalive=false, so kube-proxy picks an endpoint
# per request rather than per long-lived connection.
#
# Env: see hack/lib.sh, plus CANARY_MIN_PCT (6), CANARY_MAX_PCT (14),
#      LOAD_RPS (50), LOAD_DURATION (60s), ROLLOUT_TIMEOUT seconds (180).
set -eu

SCRIPT=VERIFY-CANARY
. "$(dirname "$0")/lib.sh"

CANARY_MIN_PCT=${CANARY_MIN_PCT:-6}
CANARY_MAX_PCT=${CANARY_MAX_PCT:-14}
LOAD_RPS=${LOAD_RPS:-50}
LOAD_DURATION=${LOAD_DURATION:-60s}
ROLLOUT_TIMEOUT=${ROLLOUT_TIMEOUT:-180}

POD=$(unique_name blitz-loadgen-canary)
trap 'delete_pod "$POD"' EXIT
trap 'exit 130' INT TERM

resolve_release
LOAD_SECONDS=$(duration_seconds "$LOAD_DURATION")
kctl get deployment "$FULLNAME-canary" >/dev/null 2>&1 ||
	fail "deployment $NAMESPACE/$FULLNAME-canary not found: deploy in canary mode first (make deploy-canary)"

for track in stable canary; do
	kctl rollout status "deployment/$FULLNAME-$track" --timeout="${ROLLOUT_TIMEOUT}s" >/dev/null ||
		fail "deployment $FULLNAME-$track did not finish rolling out"
done

# A split measured before every pod is an endpoint would read far from 10%.
want=$(($(kctl get deployment "$FULLNAME-stable" -o jsonpath='{.spec.replicas}') +
	$(kctl get deployment "$FULLNAME-canary" -o jsonpath='{.spec.replicas}')))
waited=0
while :; do
	conditions=$(kctl get endpointslices -l "kubernetes.io/service-name=$FULLNAME" \
		-o jsonpath='{range .items[*].endpoints[*]}{.conditions.ready}{"\n"}{end}') ||
		fail "cannot list the endpoints of Service $FULLNAME"
	ready=$(printf '%s\n' "$conditions" | grep -c '^true$' || true)
	# Exactly the stable + canary pods: any other ready endpoint would skew the split.
	[ "$ready" -eq "$want" ] && break
	[ "$waited" -lt "$ROLLOUT_TIMEOUT" ] ||
		fail "expected $want ready Service endpoints, got $ready after ${ROLLOUT_TIMEOUT}s"
	sleep 2
	waited=$((waited + 2))
done
echo "endpoints ready: $ready/$want"

start_loadgen "$POD" --rps "$LOAD_RPS" --duration "$LOAD_DURATION" \
	--simulations 1000 --concurrency 16 --keepalive=false
phase=$(wait_pod_done "$POD" $((LOAD_SECONDS + 120)))
report=$(kctl logs "$POD")
printf '%s\n' "$report"
[ "$phase" = Succeeded ] || fail "blitz-loadgen pod $phase"

errors=$(printf '%s\n' "$report" | awk '$1 == "Errors" { print $2; exit }')
canary=$(printf '%s\n' "$report" | awk '$1 == "v2-canary" { sub("%", "", $3); print $3; exit }')
[ "$errors" = 0 ] || fail "$errors requests failed"
[ -n "$canary" ] || fail "no v2-canary responses in the report"

awk -v c="$canary" -v lo="$CANARY_MIN_PCT" -v hi="$CANARY_MAX_PCT" 'BEGIN { exit !(c >= lo && c <= hi) }' ||
	fail "v2-canary share ${canary}% outside [${CANARY_MIN_PCT}%, ${CANARY_MAX_PCT}%]"
echo "PASS canary share ${canary}% within [${CANARY_MIN_PCT}%, ${CANARY_MAX_PCT}%]"
echo "VERIFY-CANARY OK"
