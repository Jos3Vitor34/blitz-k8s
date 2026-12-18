#!/bin/sh
# Runs blitz-loadgen inside the cluster against the release Service and prints
# its report. Arguments are passed to blitz-loadgen (see SPEC.md section 6.1),
# e.g. `sh hack/load.sh --rps 40 --duration 2m --simulations 20000`.
#
# Env: see hack/lib.sh, plus LOAD_TIMEOUT seconds (900).
set -eu

SCRIPT=LOAD
. "$(dirname "$0")/lib.sh"

LOAD_TIMEOUT=${LOAD_TIMEOUT:-900}
POD="blitz-loadgen-$(date +%s)"
trap 'delete_pod "$POD"' EXIT
trap 'exit 130' INT TERM

kctl get service "$RELEASE" >/dev/null 2>&1 || fail "service $NAMESPACE/$RELEASE not found in context $KUBE_CONTEXT"
start_loadgen "$POD" "$@"
phase=$(wait_pod_done "$POD" "$LOAD_TIMEOUT")
kctl logs "$POD"
[ "$phase" = Succeeded ] || fail "blitz-loadgen pod $phase"
