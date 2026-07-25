#!/usr/bin/env bash
# Ensures the local minikube cluster Weaverloop develops against is up.
#
# Why minikube (Hyper-V driver) and not k3d/kind-on-Docker-Desktop: the
# original Phase 0 setup ran k3d on Docker Desktop, but Docker Desktop's
# engine proved unreliable on this stack (repeated wedging) and was retired
# on 2026-07-22 — see CLAUDE.md ("Local dev target"). minikube with the
# Hyper-V driver boots its own small Linux VM with its own container
# runtime inside, so there is no Docker Desktop / WSL2 layer involved at
# all (which also makes the old k3s cgroup-v1 image pin this script used
# to carry obsolete — the minikube VM image controls its own cgroup setup).
#
# IMPORTANT: this is the *default* minikube profile ("minikube"), shared
# between weaverloop and trustloop (separated by namespace inside the
# cluster), not a per-repo cluster like the old `topoloop-dev` k3d one.
# That's why there is no `delete` subcommand any more — tearing the
# cluster down would take the other project's environment with it.
#
# `minikube start` is idempotent: on an already-running cluster it's a
# cheap reconcile/no-op, so re-running this script is always safe.
#
# Usage:
#   hack/dev-cluster.sh            ensure the shared minikube cluster is up
#
# Env overrides:
#   MINIKUBE_HOME     (default on Windows: D:\minikube — the VM image and
#                      profile state live on D: because C: is nearly full;
#                      see CLAUDE.md. Everyone touching this cluster must
#                      use the same MINIKUBE_HOME or minikube won't find
#                      the existing profile and will try to create a new VM.)
#   MINIKUBE_DRIVER   (default: hyperv)
#   MINIKUBE_MEMORY   (default: 6g)
#   MINIKUBE_CPUS     (default: 4)
set -euo pipefail

MINIKUBE_DRIVER="${MINIKUBE_DRIVER:-hyperv}"
MINIKUBE_MEMORY="${MINIKUBE_MEMORY:-6g}"
MINIKUBE_CPUS="${MINIKUBE_CPUS:-4}"

# On Windows the profile lives on D: (see header). Only default this on
# Windows shells (Git Bash reports msys/cygwin) — on Mac/Linux minikube's
# own default (~/.minikube) is fine and a D:\ path would be nonsense.
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*)
    export MINIKUBE_HOME="${MINIKUBE_HOME:-D:\\minikube}"
    ;;
esac

log() { echo "[dev-cluster] $*"; }

require() {
  # Fail fast with a clear message instead of a confusing downstream error
  # if a prerequisite tool isn't on PATH.
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "[dev-cluster] required tool '$1' not found on PATH" >&2
    exit 1
  fi
}

require minikube
require kubectl

if [ "${1:-}" = "delete" ]; then
  # The old k3d version of this script supported `delete`. The minikube
  # cluster is shared with trustloop, so this script deliberately refuses
  # to tear it down — if you *really* mean it (e.g. the VM is corrupt and
  # both projects need a fresh start), run `minikube delete` yourself.
  echo "[dev-cluster] refusing: the default minikube profile is SHARED between weaverloop and trustloop (see CLAUDE.md)." >&2
  echo "[dev-cluster] If you really need to destroy it for both projects, run 'minikube delete' manually." >&2
  exit 1
fi

# Fast path: if the API server already answers on the 'minikube' context,
# the cluster is up — no need to invoke `minikube start` at all. (Talking
# straight to the API server also works for users who can run kubectl but
# whose shell can't manage Hyper-V VMs — `minikube` lifecycle commands
# need Hyper-V Administrators membership, plain kubectl does not.)
if kubectl --context minikube cluster-info >/dev/null 2>&1; then
  log "shared minikube cluster is already running — reusing it"
else
  log "starting shared minikube cluster (driver=${MINIKUBE_DRIVER}, memory=${MINIKUBE_MEMORY}, cpus=${MINIKUBE_CPUS}, MINIKUBE_HOME=${MINIKUBE_HOME:-<minikube default>})"
  # --memory/--cpus only apply on first-ever creation of the VM; on an
  # existing profile `minikube start` ignores them and just boots/reconciles
  # what's there (it warns, harmlessly, if they differ).
  minikube start \
    --driver="$MINIKUBE_DRIVER" \
    --memory="$MINIKUBE_MEMORY" \
    --cpus="$MINIKUBE_CPUS"
fi

# `minikube start` already writes the kubeconfig entry and switches the
# current context, but the fast path above doesn't — make it explicit and
# idempotent for both branches, so the rest of hack/*.sh (which use the
# current context) always land on this cluster.
kubectl config use-context minikube >/dev/null

log "waiting for node to report Ready"
kubectl wait --for=condition=Ready node --all --timeout=120s

log "shared minikube cluster is up:"
kubectl get nodes -o wide
