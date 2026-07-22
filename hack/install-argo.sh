#!/usr/bin/env bash
# Installs Argo Workflows into the cluster created by dev-cluster.sh.
#
# Why Argo owns execution: see ROADMAP.md ("Adopted, not built"). This
# script installs the upstream "quick-start-minimal" manifest, which is the
# bundle Argo itself recommends for local/dev use: it wires up the workflow
# controller, the Argo Server API/UI, a Minio instance for artifact storage,
# and — importantly — RBAC that lets Workflows submitted by the namespace's
# `default` ServiceAccount actually run. The full production install
# (multi-namespace RBAC, external Postgres, SSO, etc.) is deliberately out
# of scope for a single-developer local cluster.
#
# Usage:
#   hack/install-argo.sh
#
# Env overrides:
#   ARGO_NAMESPACE   (default: argo)
#   ARGO_VERSION     (default: v4.0.8 — pinned, not "latest", so this script
#                     behaves the same today and in six months)
set -euo pipefail

ARGO_NAMESPACE="${ARGO_NAMESPACE:-argo}"
ARGO_VERSION="${ARGO_VERSION:-v4.0.8}"
MANIFEST_URL="https://raw.githubusercontent.com/argoproj/argo-workflows/${ARGO_VERSION}/manifests/quick-start-minimal.yaml"

log() { echo "[install-argo] $*"; }

require() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "[install-argo] required tool '$1' not found on PATH" >&2
    exit 1
  fi
}

require kubectl

if ! kubectl cluster-info >/dev/null 2>&1; then
  echo "[install-argo] no reachable cluster — run hack/dev-cluster.sh first" >&2
  exit 1
fi

log "ensuring namespace '${ARGO_NAMESPACE}' exists"
# `create ... --dry-run=client -o yaml | apply` is the standard idiom for an
# idempotent "create if missing" — plain `kubectl create namespace` errors
# out on a second run, which would break re-running this script.
kubectl create namespace "$ARGO_NAMESPACE" --dry-run=client -o yaml | kubectl apply -f -

log "applying Argo Workflows ${ARGO_VERSION} (quick-start-minimal) from upstream"
# --server-side instead of the default client-side `apply`: the Argo
# CustomResourceDefinitions (Workflow, WorkflowTemplate, CronWorkflow, ...)
# embed large OpenAPI schemas. Client-side apply stores a full copy of the
# previous config in the `kubectl.kubernetes.io/last-applied-configuration`
# annotation, which blows past Kubernetes' 262144-byte annotation limit for
# objects this size and fails with "metadata.annotations: Too long".
# Server-side apply tracks field ownership on the API server instead, so it
# doesn't hit that ceiling. --force-conflicts lets re-running this script
# win ownership of fields back from a previous run of itself.
kubectl apply --server-side --force-conflicts -n "$ARGO_NAMESPACE" -f "$MANIFEST_URL"

log "waiting for workflow-controller to become available"
kubectl wait --for=condition=Available deployment/workflow-controller -n "$ARGO_NAMESPACE" --timeout=180s

log "waiting for argo-server to become available"
kubectl wait --for=condition=Available deployment/argo-server -n "$ARGO_NAMESPACE" --timeout=180s

log "Argo Workflows is installed in namespace '${ARGO_NAMESPACE}':"
kubectl get pods -n "$ARGO_NAMESPACE"
