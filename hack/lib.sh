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

# resolve_release: sets FULLNAME to the name of the release's Service. The chart
# names its objects "<release>-blitz-engine" unless the release name already
# contains "blitz-engine" (or fullnameOverride is set), so ask the cluster
# instead of assuming FULLNAME=RELEASE. Deployments and the HPA are named
# "$FULLNAME-stable" / "$FULLNAME-canary".
resolve_release() {
	names=$(kctl get services -l "app.kubernetes.io/instance=$RELEASE" \
		-o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}') ||
		fail "cannot list Services for release $RELEASE in $NAMESPACE (context $KUBE_CONTEXT)"
	FULLNAME=$(printf '%s\n' "$names" | sed -n '1p')
	[ -n "$FULLNAME" ] ||
		fail "no Service for release $RELEASE in $NAMESPACE (context $KUBE_CONTEXT): deploy first"
}

# unique_name <prefix>: a pod name that two runs in the same second do not share.
unique_name() {
	echo "$1-$(date +%s)-$$"
}

# duration_seconds <go duration>: whole seconds (rounded up) of a Go-style
# duration made of h/m/s/ms parts, such as 90s, 2m, 1m30s or 1h. Fails the
# script on anything else.
duration_seconds() {
	secs=$(printf '%s\n' "$1" | awk '
		{
			if (NR > 1 || $0 == "") { bad = 1; exit 1 }
			s = $0; total = 0
			while (s != "") {
				if (!match(s, /^[0-9]+(\.[0-9]+)?(ms|h|m|s)/)) { bad = 1; exit 1 }
				part = substr(s, 1, RLENGTH); s = substr(s, RLENGTH + 1)
				match(part, /[a-z]+$/); unit = substr(part, RSTART); n = substr(part, 1, RSTART - 1) + 0
				total += n * (unit == "h" ? 3600 : unit == "m" ? 60 : unit == "s" ? 1 : 0.001)
			}
			out = (total == int(total)) ? total : int(total) + 1
		}
		END {
			if (bad || NR != 1) exit 1
			printf "%d", out
		}') || fail "cannot parse duration '$1' (use e.g. 90s, 2m, 1m30s)"
	echo "$secs"
}

# wait_pod_done <name> <timeout seconds>: polls until the pod Succeeded or
# Failed and prints that phase. Fails the script on timeout, or at once when
# the container cannot start (missing image, bad config). A failed poll (an
# API blip) is retried until the timeout. Polling avoids `kubectl run -i`,
# whose attach races short-lived containers.
wait_pod_done() {
	waited=0
	while :; do
		state=$(kctl get pod "$1" -o \
			jsonpath='{.status.phase}|{.status.containerStatuses[0].state.waiting.reason}' 2>/dev/null) ||
			state="unknown|"
		phase=${state%%|*}
		reason=${state#*|}
		case "$phase" in
		Succeeded | Failed)
			echo "$phase"
			return 0
			;;
		esac
		case "$reason" in
		ErrImageNeverPull)
			fail "pod $1 cannot start: $reason (load the image into Kind with make kind-load)"
			;;
		ErrImagePull | ImagePullBackOff | InvalidImageName | CreateContainerConfigError | CreateContainerError)
			fail "pod $1 cannot start: $reason"
			;;
		esac
		[ "$waited" -lt "$2" ] || fail "pod $1 still ${phase:-pending}${reason:+ ($reason)} after ${2}s"
		sleep 2
		waited=$((waited + 2))
	done
}

# start_loadgen <pod name> <blitz-loadgen args...>: starts blitz-loadgen in the
# cluster against the release Service (call resolve_release first). kube-proxy
# balances per connection, so load must come from inside the cluster to spread
# across pods.
start_loadgen() {
	pod=$1
	shift
	kctl run "$pod" --image="$LOADGEN_IMAGE" --image-pull-policy=Never --restart=Never \
		-- --url "http://$FULLNAME/api/v1/simulate" "$@" >/dev/null
}
