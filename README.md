# Topoloop

A Kubernetes-native, topology-first platform for building and running agentic workflows. Design agent topologies — sequential, hierarchical, hub-and-spoke, hybrid — as first-class objects, run them on your own cluster against local or remote models, and route cheap/local models first to cut paid API token spend.

Status: **pre-MVP.** See [ROADMAP.md](ROADMAP.md) for the phased plan and current MVP scope.

## Why

Most agent frameworks (CrewAI, LangGraph) are code-first Python libraries with no deployment story of their own. Most workflow platforms (Kestra, Windmill, n8n-likes) treat AI as a bolt-on node type, not a first-class topology. Topoloop treats the *shape* of how agents talk to each other — hierarchical, sequential, hub-and-spoke, hybrid — as the core abstraction, compiled down to [Argo Workflows](https://argoproj.github.io/workflows/) running natively on Kubernetes.

## Design principles

- **Kubernetes-native, not Kubernetes-optional.** Topologies are Custom Resources; execution is real pods on a real (if local) cluster — see [../plan](../../plan) for the reasoning.
- **Don't reinvent solved infrastructure.** Argo Workflows handles pod scheduling, retries, and durable execution. Topoloop's job is the topology-to-workflow compiler, the UI, and the model-cost router — not another DAG engine.
- **Local-first.** Designed to run comfortably on a single developer machine via [k3d](https://k3d.io/) on Docker Desktop, not just in a cloud cluster.
- **Open source, Apache 2.0.** See [LICENSE](LICENSE).

## Status

Phase 0 (environment) is done — see [ROADMAP.md](ROADMAP.md) for MVP progress. Nothing topology-related is runnable yet.

## Quickstart (Phase 0: local environment)

Prerequisites, installed yourself (deliberately not scripted — see comments in `hack/*.sh` for why each one is a "bring your own" rather than an auto-install):

- [Docker Desktop](https://www.docker.com/products/docker-desktop/), running (`docker info` should succeed)
- [k3d](https://k3d.io/) — `choco install k3d` (Windows), `brew install k3d` (Mac), or the [install script](https://github.com/k3d-io/k3d#get) (Linux, or anywhere `choco`/`brew` aren't available or need elevation you don't have — it installs to a user-writable location on PATH)
- [Helm](https://helm.sh/) — `choco install kubernetes-helm` (Windows), `brew install helm` (Mac), or the [install script](https://helm.sh/docs/intro/install/#from-script) (same "no admin rights" fallback as k3d above)
- [Ollama](https://ollama.com/download), running as its usual background service/app
- `kubectl` (ships with Docker Desktop on Windows/Mac)

Then, from a clean clone:

```sh
hack/dev-up.sh
```

This creates a local k3d cluster (`topoloop-dev`), installs Argo Workflows into it via its official Helm chart, pulls a small local model into Ollama (`llama3.2:3b` by default), and finishes by submitting a real Argo Workflow that calls that model and checking it gets a real answer back — end-to-end proof the pieces actually talk to each other, not just that each one is individually running.

Run the pieces individually if you want more control:

| Script | Does |
|---|---|
| `hack/dev-cluster.sh` | Create (or reuse) the `topoloop-dev` k3d cluster. `hack/dev-cluster.sh delete` tears it down. |
| `hack/install-argo.sh` | Install Argo Workflows via its official Helm chart (`argo/argo-helm`, pinned chart version) into the `argo` namespace. |
| `hack/pull-ollama-model.sh` | Ensure Ollama is running and has the model pulled. |
| `hack/verify.sh` | Submit `hack/workflows/ollama-smoke-test.yaml` and confirm it succeeds. |

### Windows/Docker Desktop quirks hit along the way

- **k3d cluster creation timing out on Docker Desktop's WSL2 backend, with the log stuck at "Injecting records for hostAliases... Failed Cluster Start... waiting for log line `cluster dns configmap`":** the actual cause doesn't show up in that log line at all — it's the k3s kubelet crash-looping because Docker Desktop's WSL2 VM presents `cgroup v1` (`docker info | grep Cgroup`), and current k3s builds hard-fail startup on cgroup v1. The proper fix (forcing cgroup v2 via a machine-wide `.wslconfig` + `wsl --shutdown` + Docker Desktop restart) is out of scope for a repo script — it's a host-wide change, not a Topoloop-specific one. `hack/dev-cluster.sh` instead pins an older k3s image (`rancher/k3s:v1.30.6-k3s1`, predates the hard failure) via k3d's `--image` flag, scoped to just this cluster. If you've already fixed cgroups at the OS level, feel free to override with `K3S_IMAGE=rancher/k3s:latest hack/dev-cluster.sh` (or just drop the pin in the script).
- **Reaching Ollama (running on the Windows host, not in the cluster) from inside an Argo Workflow pod:** use `host.k3d.internal` — k3d auto-injects this DNS name into the cluster pointing at the Docker Desktop host, specifically for this "reach a service running on the host machine" case. Plain `host.docker.internal` is not guaranteed to resolve inside pods (it's a Docker-level container convenience, not a Kubernetes/CoreDNS one).
- **The Helm chart's default RBAC doesn't let workflow pods run:** unlike the upstream `quick-start-minimal` manifest (which grants the namespace's `default` ServiceAccount permission to run workflows), the `argo-workflows` Helm chart creates a dedicated `argo-workflow` ServiceAccount that's off by default (`workflow.serviceAccount.create: false`) and only wires up RBAC for the namespace(s) listed in `controller.workflowNamespaces` (default: `[default]`, not `argo`). `hack/argo-values.yaml` turns the ServiceAccount on and points `workflowNamespaces` at `argo`; every submitted Workflow (see `hack/workflows/ollama-smoke-test.yaml`) sets `spec.serviceAccountName: argo-workflow` to use it. Without both halves of this, workflow pods hang instead of completing — the emissary executor's `wait` container can't patch pod status without API access.
- **A model silently pulled/verified being the wrong one:** if your shell already has `OLLAMA_MODEL`/`OLLAMA_HOST` exported for unrelated reasons (e.g. another project's tooling), a naive `${OLLAMA_MODEL:-llama3.2:3b}` default silently defers to that ambient value instead. `hack/pull-ollama-model.sh` uses `TOPOLOOP_OLLAMA_MODEL`/`TOPOLOOP_OLLAMA_HOST` instead, specifically to avoid colliding with whatever else might already be set in your environment.
