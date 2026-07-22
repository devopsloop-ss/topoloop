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

### Phase 1: Topology/Run CRDs

The `Topology` and `Run` Custom Resource Definitions (see ROADMAP.md Phase 1) install via their own Helm chart, `charts/topoloop/` — same "Helm, not raw `kubectl apply`" rule as Argo above (see CLAUDE.md):

```sh
helm install topoloop charts/topoloop
kubectl get crds | grep topoloop.dev
kubectl explain topology
kubectl explain run
```

Try the samples (a Topology is still a passive definition with no reconciler logic of its own — it's Runs that reconcile against it; see ROADMAP.md ticket #4 for the Topology-to-Argo-Workflow compiler still to come):

```sh
kubectl apply -f config/samples/topology_v1alpha1_topology.yaml
kubectl apply -f config/samples/topology_v1alpha1_run.yaml
kubectl get topology
kubectl get run
```

To run the controller-runtime manager locally against whatever cluster your kubeconfig currently points at (out-of-cluster, via `go run` — this is a scaffold, not a container image yet):

```sh
go run ./cmd
```

The `Run` reconciler is real as of ticket #3: it resolves and validates `spec.topologyRef`, drives `status.phase` through `Pending` → `Validating` → `Ready`/`Failed`, and requeues purely via watches (its own status updates, plus a watch on `Topology` so a Run self-heals once a missing/invalid `Topology` is created or fixed) — no polling. It deliberately stops at `Ready`; nothing gets submitted to Argo yet, that's ticket #4. The `Topology` reconciler is still a stub — a `Topology` has no independent behavior of its own to reconcile (see internal/controller/topology_controller.go).

If you change `api/v1alpha1/*_types.go`, regenerate both the CRD manifests and the Helm chart copies of them with:

```sh
hack/sync-crds-to-chart.sh
```

### Windows/Docker Desktop quirks hit along the way

- **k3d cluster creation timing out on Docker Desktop's WSL2 backend, with the log stuck at "Injecting records for hostAliases... Failed Cluster Start... waiting for log line `cluster dns configmap`":** the actual cause doesn't show up in that log line at all — it's the k3s kubelet crash-looping because Docker Desktop's WSL2 VM presents `cgroup v1` (`docker info | grep Cgroup`), and current k3s builds hard-fail startup on cgroup v1. The proper fix (forcing cgroup v2 via a machine-wide `.wslconfig` + `wsl --shutdown` + Docker Desktop restart) is out of scope for a repo script — it's a host-wide change, not a Topoloop-specific one. `hack/dev-cluster.sh` instead pins an older k3s image (`rancher/k3s:v1.30.6-k3s1`, predates the hard failure) via k3d's `--image` flag, scoped to just this cluster. If you've already fixed cgroups at the OS level, feel free to override with `K3S_IMAGE=rancher/k3s:latest hack/dev-cluster.sh` (or just drop the pin in the script).
- **Reaching Ollama (running on the Windows host, not in the cluster) from inside an Argo Workflow pod:** use `host.k3d.internal` — k3d auto-injects this DNS name into the cluster pointing at the Docker Desktop host, specifically for this "reach a service running on the host machine" case. Plain `host.docker.internal` is not guaranteed to resolve inside pods (it's a Docker-level container convenience, not a Kubernetes/CoreDNS one).
- **The Helm chart's default RBAC doesn't let workflow pods run:** unlike the upstream `quick-start-minimal` manifest (which grants the namespace's `default` ServiceAccount permission to run workflows), the `argo-workflows` Helm chart creates a dedicated `argo-workflow` ServiceAccount that's off by default (`workflow.serviceAccount.create: false`) and only wires up RBAC for the namespace(s) listed in `controller.workflowNamespaces` (default: `[default]`, not `argo`). `hack/argo-values.yaml` turns the ServiceAccount on and points `workflowNamespaces` at `argo`; every submitted Workflow (see `hack/workflows/ollama-smoke-test.yaml`) sets `spec.serviceAccountName: argo-workflow` to use it. Without both halves of this, workflow pods hang instead of completing — the emissary executor's `wait` container can't patch pod status without API access.
- **A model silently pulled/verified being the wrong one:** if your shell already has `OLLAMA_MODEL`/`OLLAMA_HOST` exported for unrelated reasons (e.g. another project's tooling), a naive `${OLLAMA_MODEL:-llama3.2:3b}` default silently defers to that ambient value instead. `hack/pull-ollama-model.sh` uses `TOPOLOOP_OLLAMA_MODEL`/`TOPOLOOP_OLLAMA_HOST` instead, specifically to avoid colliding with whatever else might already be set in your environment.
- **No `make` on a stock Windows/Git Bash setup:** the kubebuilder-scaffolded `Makefile` assumes `make` is on PATH, which it usually isn't on Windows (and installing it via `choco install make` needs admin rights this repo doesn't assume you have). Every `make <target>` this README/CLAUDE.md mentions has a manual equivalent — e.g. `make manifests` is `./bin/controller-gen rbac:roleName=manager-role crd webhook paths="./api/v1alpha1/..." paths="./internal/controller/..." paths="./cmd/..." output:crd:artifacts:config=config/crd/bases` (see the `MANIFEST_PATHS` comment in the Makefile) — but if you do have `make` (e.g. via WSL, or it's already on PATH), the Makefile targets work as-is.
- **`controller-gen paths="./..."` failing on Windows with `no Go files in <dir>`:** this kubebuilder layout deliberately keeps no `.go` files at the module root or directly in `api/`/`internal/` (only in their leaf subdirectories, e.g. `api/v1alpha1/`). controller-gen's package loader hard-errors on that on Windows instead of just skipping the directory like it does on Linux/Mac. The Makefile's `MANIFEST_PATHS` variable lists each leaf package directory explicitly instead of relying on a single glob, which works on every OS.
- **`go test ./internal/...` (envtest) always fails in `[AfterSuite]` with `not supported by windows`:** envtest shuts down the `etcd`/`kube-apiserver` test binaries by sending them a process signal, which Go's `os.Process.Signal` doesn't support on Windows at all (not an envtest-specific bug). The tests themselves still run and their pass/fail is meaningful — only the teardown step fails, and it can leave `etcd.exe`/`kube-apiserver.exe` processes running in Task Manager for you to end manually. This is an upstream controller-runtime/Windows limitation, not something this repo works around.
