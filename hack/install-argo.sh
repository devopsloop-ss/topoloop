#!/usr/bin/env bash
# Installs Argo Workflows into the cluster created by dev-cluster.sh, via
# its official Helm chart — see CLAUDE.md ("Helm, not raw kubectl apply")
# for why every cluster-deployed component in this repo goes in this way,
# from day one rather than as a later cleanup pass.
#
# Why Argo owns execution at all: see ROADMAP.md ("Adopted, not built").
#
# An earlier version of this script used `kubectl apply --server-side`
# against Argo's upstream "quick-start-minimal" manifest directly. That
# manifest is still a reasonable reference for what a minimal local Argo
# install needs (controller + server + Minio + permissive default-SA RBAC),
# but hand-applying raw manifests means no version tracking beyond "what
# URL did we fetch", no easy upgrade/rollback, and no single tool managing
# every component the same way as the repo grows. `helm install`
# (`argo/argo-helm`'s `argo-workflows` chart) replaces it: pinned chart
# version, `helm list`/`helm history` for visibility, `helm uninstall` for
# a clean teardown.
#
# Usage:
#   hack/install-argo.sh
#
# Env overrides:
#   ARGO_NAMESPACE     (default: argo)
#   ARGO_RELEASE       (default: argo-workflows)
#   ARGO_CHART_VERSION (default: 1.0.20 — pinned, not "latest", so this
#                       script behaves the same today and in six months.
#                       Corresponds to Argo Workflows app version v4.0.7;
#                       `helm search repo argo/argo-workflows --versions`
#                       lists what's available upstream when it's time to
#                       bump this.)
set -euo pipefail

ARGO_NAMESPACE="${ARGO_NAMESPACE:-argo}"
ARGO_RELEASE="${ARGO_RELEASE:-argo-workflows}"
ARGO_CHART_VERSION="${ARGO_CHART_VERSION:-1.0.20}"
ARGO_HELM_REPO_URL="https://argoproj.github.io/argo-helm"
# Local-dev-only overrides on top of the chart's own defaults — see the
# comments in this file for what/why.
VALUES_FILE="$(dirname "$0")/argo-values.yaml"

log() { echo "[install-argo] $*"; }

require() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "[install-argo] required tool '$1' not found on PATH" >&2
    exit 1
  fi
}

require kubectl
require helm

if ! kubectl cluster-info >/dev/null 2>&1; then
  echo "[install-argo] no reachable cluster — run hack/dev-cluster.sh first" >&2
  exit 1
fi

log "ensuring the 'argo' Helm repo (argo-helm, ${ARGO_HELM_REPO_URL}) is registered"
# `helm repo add` errors on a second run if the repo is already registered
# under that name with a different URL, but is a harmless no-op if the
# name+URL both already match — which is the common case here, so no extra
# "does it already exist" check is needed before calling it.
helm repo add argo "$ARGO_HELM_REPO_URL" >/dev/null
# Refresh the local chart index so a version pin bumped in this script is
# actually available to install without the caller having to know to run
# this themselves first.
helm repo update argo >/dev/null

log "installing Argo Workflows ${ARGO_CHART_VERSION} (chart argo/argo-workflows) into namespace '${ARGO_NAMESPACE}'"
# `upgrade --install` (not `helm install`) so re-running this script is
# idempotent: it installs on a first run and reconciles any drift
# (including from a changed argo-values.yaml or ARGO_CHART_VERSION bump) on
# subsequent runs, instead of erroring with "cannot re-use a name that is
# still in use".
helm upgrade --install "$ARGO_RELEASE" argo/argo-workflows \
  --version "$ARGO_CHART_VERSION" \
  --namespace "$ARGO_NAMESPACE" \
  --create-namespace \
  --values "$VALUES_FILE" \
  --wait --timeout 180s

# `--wait` above already blocks until the chart's own Deployments/etc.
# report ready, but the explicit `kubectl wait` calls give clearer,
# component-specific errors (and a matching log line) if something did
# come up unhealthy, rather than only "helm upgrade --install" timing out
# with a fairly generic message.
log "waiting for workflow-controller to become available"
kubectl wait --for=condition=Available "deployment/${ARGO_RELEASE}-workflow-controller" -n "$ARGO_NAMESPACE" --timeout=60s

log "waiting for argo-server to become available"
kubectl wait --for=condition=Available "deployment/${ARGO_RELEASE}-server" -n "$ARGO_NAMESPACE" --timeout=60s

log "Argo Workflows is installed in namespace '${ARGO_NAMESPACE}' (Helm release '${ARGO_RELEASE}'):"
helm list -n "$ARGO_NAMESPACE"
kubectl get pods -n "$ARGO_NAMESPACE"
