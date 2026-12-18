# Shared helpers for the hack/*.sh cluster scripts. Source it after `set -eu`
# and after setting SCRIPT (the name used in failure messages).
#
# Env: KUBE_CONTEXT (default kind-blitz), NAMESPACE (blitz), RELEASE (blitz-engine),
#      LOADGEN_IMAGE (blitz-loadgen:dev).

# Keep Git Bash from rewriting "/path"-style arguments passed to kubectl.exe.
export MSYS_NO_PATHCONV=1

KUBE_CONTEXT=${KUBE_CONTEXT:-kind-blitz}
NAMESPACE=${NAMESPACE:-blitz}
RELEASE=${RELEASE:-blitz-engine}
LOADGEN_IMAGE=${LOADGEN_IMAGE:-blitz-loadgen:dev}

kctl() {
	kubectl --context "$KUBE_CONTEXT" -n "$NAMESPACE" "$@"
}

fail() {
	echo "${SCRIPT:-hack} FAIL: $*" >&2
	exit 1
}

# delete_pod <name>: removes a pod without waiting; safe when it does not exist.
delete_pod() {
	kctl delete pod "$1" --ignore-not-found --wait=false >/dev/null 2>&1 || true
}

# wait_pod_done <name> <timeout seconds>: polls until the pod Succeeded or
# Failed and prints that phase. Fails the script on timeout. Polling avoids
# `kubectl run -i`, whose attach races short-lived containers.
wait_pod_done() {
	waited=0
	while :; do
		phase=$(kctl get pod "$1" -o jsonpath='{.status.phase}')
		case "$phase" in
		Succeeded | Failed)
			echo "$phase"
			return 0
			;;
		esac
		[ "$waited" -lt "$2" ] || fail "pod $1 still ${phase:-pending} after ${2}s"
		sleep 2
		waited=$((waited + 2))
	done
}

# start_loadgen <pod name> <blitz-loadgen args...>: starts blitz-loadgen in the
# cluster against the release Service. kube-proxy balances per connection, so
# load must come from inside the cluster to spread across pods.
start_loadgen() {
	pod=$1
	shift
	kctl run "$pod" --image="$LOADGEN_IMAGE" --image-pull-policy=Never --restart=Never \
		-- --url "http://$RELEASE/api/v1/simulate" "$@" >/dev/null
}
