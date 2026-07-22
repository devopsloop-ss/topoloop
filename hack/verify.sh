#!/usr/bin/env bash
# End-to-end Phase 0 verification: submits hack/workflows/ollama-smoke-test.yaml
# to the cluster and confirms it actually completes — i.e. that an Argo
# Workflow pod can reach the host's Ollama server and get a real answer
# back, not just that the individual pieces (cluster, Argo, Ollama) each
# look healthy in isolation.
#
# Assumes hack/dev-cluster.sh, hack/install-argo.sh, and
# hack/pull-ollama-model.sh have already been run (hack/dev-up.sh does all
# four in order).
#
# Usage:
#   hack/verify.sh
#
# Env overrides:
#   ARGO_NAMESPACE   (default: argo)
set -euo pipefail

ARGO_NAMESPACE="${ARGO_NAMESPACE:-argo}"
WORKFLOW_FILE="$(dirname "$0")/workflows/ollama-smoke-test.yaml"

log() { echo "[verify] $*"; }

require() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "[verify] required tool '$1' not found on PATH" >&2
    exit 1
  fi
}

require kubectl

if ! kubectl cluster-info >/dev/null 2>&1; then
  echo "[verify] no reachable cluster — run hack/dev-cluster.sh first" >&2
  exit 1
fi

log "submitting smoke-test workflow"
# `kubectl create` (not `apply`) because this manifest uses `generateName`,
# not a fixed `name` — apply requires a deterministic name to diff against.
WORKFLOW_NAME=$(kubectl create -f "$WORKFLOW_FILE" -o jsonpath='{.metadata.name}')
log "workflow '${WORKFLOW_NAME}' submitted in namespace '${ARGO_NAMESPACE}'"

log "waiting for it to finish (up to 120s)"
phase=""
for _ in $(seq 1 60); do
  phase=$(kubectl get workflow "$WORKFLOW_NAME" -n "$ARGO_NAMESPACE" -o jsonpath='{.status.phase}' 2>/dev/null || echo "")
  case "$phase" in
    Succeeded|Failed|Error) break ;;
  esac
  sleep 2
done

log "final phase: ${phase:-<none — workflow never reported a phase>}"

# The workflow-controller labels every pod it creates for a workflow with
# `workflows.argoproj.io/workflow=<workflow-name>`, so we can find "the"
# pod without having to know Argo's internal pod-naming scheme.
POD_NAME=$(kubectl get pods -n "$ARGO_NAMESPACE" -l "workflows.argoproj.io/workflow=${WORKFLOW_NAME}" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || echo "")

if [ -n "$POD_NAME" ]; then
  log "--- pod logs (${POD_NAME}) ---"
  kubectl logs -n "$ARGO_NAMESPACE" "$POD_NAME" -c main 2>&1 || true
  log "--- end pod logs ---"
fi

if [ "$phase" != "Succeeded" ]; then
  echo "[verify] smoke test did NOT succeed (phase: ${phase:-none}) — see pod logs and 'kubectl describe workflow ${WORKFLOW_NAME} -n ${ARGO_NAMESPACE}' above/for details" >&2
  exit 1
fi

log "SUCCESS — Argo Workflow pod reached Ollama on the host and got a real model response back."
