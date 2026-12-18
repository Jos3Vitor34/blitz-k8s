#!/bin/sh
# Creates the Kind cluster (unless it exists) and installs metrics-server.
# Safe to re-run. Env: CLUSTER (default blitz), KIND_CONFIG.
set -eu

CLUSTER=${CLUSTER:-blitz}
KIND_CONFIG=${KIND_CONFIG:-deploy/kind/cluster-config.yaml}
CONTEXT="kind-$CLUSTER"

if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
	echo "cluster \"$CLUSTER\" already exists"
else
	kind create cluster --name "$CLUSTER" --config "$KIND_CONFIG" --wait 180s
fi

kubectl --context "$CONTEXT" apply -k deploy/kind/metrics-server
kubectl --context "$CONTEXT" -n kube-system rollout status deployment/metrics-server --timeout=180s
kubectl --context "$CONTEXT" get nodes
