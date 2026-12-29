#!/bin/sh
# Live check for SPEC.md acceptance criterion 9: Prometheus scrapes every ready
# blitz-engine pod through the ServiceMonitor, kube-state-metrics reports the
# HPA, and Grafana serves the provisioned dashboard to an anonymous viewer.
# Needs `make monitoring-up` and a deployed release.
#
# Env: see hack/lib.sh, plus MONITORING_NAMESPACE (monitoring), GRAFANA_SERVICE
#      (monitoring-grafana) and MONITORING_TIMEOUT seconds per check (120).
set -eu

SCRIPT=VERIFY-MONITORING
. "$(dirname "$0")/lib.sh"

MONITORING_NAMESPACE=${MONITORING_NAMESPACE:-monitoring}
GRAFANA_SERVICE=${GRAFANA_SERVICE:-monitoring-grafana}
MONITORING_TIMEOUT=${MONITORING_TIMEOUT:-120}

# get_service <service:port> <path>: GET through the API server proxy, which
# needs no port-forward and no extra pod.
get_service() {
	kubectl --context "$KUBE_CONTEXT" get --raw \
		"/api/v1/namespaces/$MONITORING_NAMESPACE/services/$1/proxy$2"
}

# prom_value <promql>: the value of the first series, or nothing.
prom_value() {
	query=$(printf '%s' "$1" | sed -e 's/%/%25/g' -e 's/ /%20/g' -e 's/"/%22/g' -e 's/{/%7B/g' \
		-e 's/}/%7D/g' -e 's/=/%3D/g' -e 's/+/%2B/g' -e 's/&/%26/g')
	get_service prometheus-operated:9090 "/api/v1/query?query=$query" |
		sed -n 's/.*"value":\[[0-9.]*,"\([^"]*\)"\].*/\1/p'
}

ready_pods() {
	kctl get deployments -l "app.kubernetes.io/instance=$RELEASE" \
		-o jsonpath='{range .items[*]}{.status.readyReplicas}{"\n"}{end}' | awk '{ s += $1 } END { print s + 0 }'
}

# The checks below print their result and succeed, or fail to be retried.
check_targets() {
	up=$(prom_value "sum(up{namespace=\"$NAMESPACE\",service=\"$FULLNAME\"})") || return 1
	ready=$(ready_pods) || return 1
	[ "$ready" -gt 0 ] && [ "$up" = "$ready" ] && echo "$up of $ready ready pods scraped"
}

check_metrics() {
	n=$(prom_value "count(blitz_simulations_inflight{namespace=\"$NAMESPACE\",service=\"$FULLNAME\"})") || return 1
	[ -n "$n" ] && echo "blitz_* series from $n pods"
}

check_hpa() {
	desired=$(prom_value "max(kube_horizontalpodautoscaler_status_desired_replicas{namespace=\"$NAMESPACE\",horizontalpodautoscaler=\"$FULLNAME-stable\"})") || return 1
	[ -n "$desired" ] && echo "HPA desired replicas = $desired"
}

check_dashboard() {
	get_service "$GRAFANA_SERVICE:80" /api/dashboards/uid/blitz-engine | grep -q '"title":"blitz-engine"' &&
		echo "dashboard served to an anonymous viewer"
}

# retry <label> <check>: new targets and dashboards take a few seconds to show up.
retry() {
	deadline=$(($(date +%s) + MONITORING_TIMEOUT))
	until result=$("$2" 2>/dev/null); do
		[ "$(date +%s)" -lt "$deadline" ] || fail "$1: not true after ${MONITORING_TIMEOUT}s"
		sleep 3
	done
	echo "ok  $1: $result"
}

resolve_release
retry "ServiceMonitor targets" check_targets
retry "engine metrics" check_metrics
# Canary mode has no HPA.
if kctl get hpa "$FULLNAME-stable" >/dev/null 2>&1; then
	retry "kube-state-metrics" check_hpa
fi
retry "Grafana" check_dashboard
echo "VERIFY-MONITORING OK"
