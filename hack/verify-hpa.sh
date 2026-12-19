#!/bin/sh
# Live check for SPEC.md acceptance criterion 6: under blitz-loadgen load the
# HPA scales blitz-engine-stable above 1 replica, then back to 1 after the load
# stops. Needs the release in HPA mode (`make deploy`).
#
# Env: see hack/lib.sh, plus MIN_SCALE_OUT (pass when replicas exceed it, 1),
#      SCALE_OUT_TIMEOUT (240) and SCALE_DOWN_TIMEOUT (300) seconds, LOAD_RPS (40),
#      LOAD_SIMULATIONS (20000), LOAD_DURATION (300s; the pod is stopped early).
set -eu

SCRIPT=VERIFY-HPA
. "$(dirname "$0")/lib.sh"

MIN_SCALE_OUT=${MIN_SCALE_OUT:-1}
SCALE_OUT_TIMEOUT=${SCALE_OUT_TIMEOUT:-240}
SCALE_DOWN_TIMEOUT=${SCALE_DOWN_TIMEOUT:-300}
LOAD_RPS=${LOAD_RPS:-40}
LOAD_SIMULATIONS=${LOAD_SIMULATIONS:-20000}
LOAD_DURATION=${LOAD_DURATION:-300s}

POD=$(unique_name blitz-loadgen-hpa)
START=$(date +%s)

trap 'delete_pod "$POD"' EXIT
trap 'exit 130' INT TERM

resolve_release
HPA="$FULLNAME-stable"
kctl get hpa "$HPA" >/dev/null 2>&1 || fail "HPA $NAMESPACE/$HPA not found: deploy in HPA mode first (make deploy)"

# sample prints "<current>|<desired>|<cpu%>" from the HPA status. The fixed
# delimiter keeps the columns in place when a field is still empty.
sample() {
	kctl get hpa "$HPA" -o \
		jsonpath='{.status.currentReplicas}|{.status.desiredReplicas}|{.status.currentMetrics[0].resource.current.averageUtilization}'
}

# watch_until <timeout> <awk condition on $1=current>: logs the timeline until the condition holds.
watch_until() {
	deadline=$(($(date +%s) + $1))
	while :; do
		# A failed poll (an API blip) reads as empty fields and is retried.
		s=$(sample 2>/dev/null) || s="||"
		IFS='|' read -r cur desired cpu <<EOF
$s
EOF
		printf 't=%4ss  replicas=%s  desired=%s  cpu=%s%%\n' "$(($(date +%s) - START))" "${cur:-?}" "${desired:-?}" "${cpu:-?}"
		if [ -n "$cur" ] && awk -v cur="$cur" "BEGIN { exit !($2) }"; then
			return 0
		fi
		[ "$(date +%s)" -lt "$deadline" ] || return 1
		sleep 5
	done
}

# Start from 1 replica, or a leftover scale-out (e.g. from a previous run)
# would pass the scale-out check without any new load.
echo "waiting for a 1-replica baseline"
watch_until "$SCALE_DOWN_TIMEOUT" "cur == 1" ||
	fail "HPA is not at a 1-replica baseline after ${SCALE_DOWN_TIMEOUT}s"
# Keep-alive stays on: every connection lands on the single baseline pod, which
# saturates it and drives the scale-out this check measures. Spreading load to
# the new pods is not needed here (verify-canary uses --keepalive=false for that).
start_loadgen "$POD" --rps "$LOAD_RPS" --duration "$LOAD_DURATION" \
	--simulations "$LOAD_SIMULATIONS" --concurrency 32
echo "load started: pod $POD, ${LOAD_RPS} rps x ${LOAD_SIMULATIONS} simulations"

watch_until "$SCALE_OUT_TIMEOUT" "cur > $MIN_SCALE_OUT" ||
	fail "HPA did not scale above $MIN_SCALE_OUT replicas within ${SCALE_OUT_TIMEOUT}s"
echo "PASS scale-out: replicas above $MIN_SCALE_OUT"

delete_pod "$POD"
echo "load stopped; waiting for scale-down (stabilization window 60s)"

watch_until "$SCALE_DOWN_TIMEOUT" "cur == 1" ||
	fail "HPA did not scale back to 1 replica within ${SCALE_DOWN_TIMEOUT}s"
echo "PASS scale-down: back to 1 replica"
echo "VERIFY-HPA OK"
