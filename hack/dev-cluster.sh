#!/usr/bin/env bash
# Creates (or reuses) the local k3d cluster Topoloop develops against.
#
# Why k3d and not `kind` or a cloud cluster: see ROADMAP.md and CLAUDE.md.
# k3d runs k3s (a lightweight, CNCF-certified Kubernetes distribution) inside
# Docker containers, so "creating a cluster" really means "starting a few
# extra containers" — cheap enough to leave running, and disposable enough
# to nuke and recreate whenever something gets into a weird state.
#
# Usage:
#   hack/dev-cluster.sh            create (or reuse) the dev cluster
#   hack/dev-cluster.sh delete     tear it down
#
# Env overrides:
#   CLUSTER_NAME   (default: topoloop-dev)
set -euo pipefail

# Named specifically (not just "dev") so it doesn't collide with unrelated
# k3d clusters that might already exist on the machine for other projects.
CLUSTER_NAME="${CLUSTER_NAME:-topoloop-dev}"

# --- Windows/Docker Desktop quirk: cgroup v1 vs v2 -------------------------
# k3d's default k3s image (whatever it most recently bundled) may refuse to
# start on a Docker Desktop-for-Windows host: Docker Desktop's WSL2 VM here
# reports `Cgroup Version: 1` (`docker info | grep Cgroup`), and current k3s
# kubelet builds hard-fail startup on cgroup v1 with:
#   "failed to validate kubelet configuration ... kubelet is configured to
#    not run on a host using cgroup v1"
# The kubelet then crash-loops, the server container never reaches the
# milestone k3d waits for, and `k3d cluster create` times out and rolls
# back — the create looks like it "just hangs and fails", with no obvious
# link back to cgroups unless you go read `docker logs <server-container>`.
#
# The real fix is enabling cgroup v2 for Docker Desktop's WSL2 VM (a
# machine-wide `.wslconfig` change + `wsl --shutdown` + Docker Desktop
# restart) — deliberately NOT done by this script, since it reaches outside
# this repo and affects every other WSL/Docker workload on the machine, not
# just Topoloop. Pinning an older k3s image that predates the hard failure
# is scoped to this cluster only, so that's what we do here instead.
# Bump this if/when the host's cgroup setup is fixed at the OS level, or if
# this pin starts trailing k3d too far behind.
K3S_IMAGE="${K3S_IMAGE:-rancher/k3s:v1.30.6-k3s1}"

log() { echo "[dev-cluster] $*"; }

require() {
  # Fail fast with a clear message instead of a confusing downstream error
  # if a prerequisite tool isn't on PATH.
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "[dev-cluster] required tool '$1' not found on PATH" >&2
    exit 1
  fi
}

require docker
require k3d
require kubectl

# `docker info` both confirms the CLI can reach a daemon *and* that Docker
# Desktop's VM is actually up (on Windows/Mac, `docker` can be on PATH while
# the Desktop app itself is still starting or not running at all).
if ! docker info >/dev/null 2>&1; then
  echo "[dev-cluster] Docker daemon is not reachable — is Docker Desktop running?" >&2
  exit 1
fi

if [ "${1:-}" = "delete" ]; then
  log "deleting cluster '${CLUSTER_NAME}'"
  k3d cluster delete "$CLUSTER_NAME"
  exit 0
fi

# k3d cluster names must be unique per Docker host; check before creating so
# re-running this script (e.g. after a partial failure elsewhere) is a no-op
# instead of an error, and so we never clobber a cluster we didn't create.
if k3d cluster list -o json 2>/dev/null | grep -q "\"name\":\"${CLUSTER_NAME}\""; then
  log "cluster '${CLUSTER_NAME}' already exists — reusing it"
else
  log "creating k3d cluster '${CLUSTER_NAME}' (k3s image: ${K3S_IMAGE})"
  # --wait blocks until the k3s server reports ready, so callers don't have
  # to poll themselves before talking to the API server.
  k3d cluster create "$CLUSTER_NAME" --image "$K3S_IMAGE" --wait --timeout 120s
fi

# `k3d cluster create` already merges kubeconfig and switches context for a
# freshly-created cluster, but this makes that explicit and idempotent for
# the "already exists, reusing it" branch above too (e.g. if some other
# kubectl context was active when this script was re-run).
k3d kubeconfig merge "$CLUSTER_NAME" --kubeconfig-switch-context >/dev/null

log "waiting for node to report Ready"
kubectl wait --for=condition=Ready node --all --timeout=120s

log "cluster '${CLUSTER_NAME}' is up:"
kubectl get nodes -o wide
