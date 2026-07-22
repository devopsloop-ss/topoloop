#!/usr/bin/env bash
# The "one script" from ROADMAP.md Phase 0's done-criteria: fresh clone to
# "cluster up, Argo installed via Helm, Ollama answering a test prompt" in
# one go. Just runs the other hack/*.sh scripts in dependency order — see
# each of those for what/why of the individual steps.
#
# Usage:
#   hack/dev-up.sh          set up cluster + Argo + Ollama, then verify
#   hack/dev-up.sh --no-verify   skip the smoke-test workflow at the end
set -euo pipefail

HACK_DIR="$(cd "$(dirname "$0")" && pwd)"

echo "[dev-up] 1/4 — minikube cluster"
"$HACK_DIR/dev-cluster.sh"

echo
echo "[dev-up] 2/4 — Argo Workflows (Helm)"
"$HACK_DIR/install-argo.sh"

echo
echo "[dev-up] 3/4 — Ollama model"
"$HACK_DIR/pull-ollama-model.sh"

if [ "${1:-}" = "--no-verify" ]; then
  echo
  echo "[dev-up] skipping verification (--no-verify passed)"
  exit 0
fi

echo
echo "[dev-up] 4/4 — end-to-end verification (Argo Workflow pod -> host Ollama)"
"$HACK_DIR/verify.sh"

echo
echo "[dev-up] done. Try: kubectl get pods -A   /   kubectl -n argo get workflows"
