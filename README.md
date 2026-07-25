# Weaverloop

A Kubernetes-native, topology-first platform for building and running agentic workflows. Design agent topologies — sequential, hierarchical, hub-and-spoke, hybrid — as first-class objects, run them on your own cluster against local or remote models, and route cheap/local models first to cut paid API token spend. The name follows the [Animal]Loop convention: weaver birds build intricate interwoven nests, which is exactly what a topology-first workflow platform does with agents.

Formerly Topoloop; renamed 2026-07-25 per the [Animal]Loop naming convention.

Status: **pre-MVP.** See [ROADMAP.md](ROADMAP.md) for the phased plan and current MVP scope.

## Why

Most agent frameworks (CrewAI, LangGraph) are code-first Python libraries with no deployment story of their own. Most workflow platforms (Kestra, Windmill, n8n-likes) treat AI as a bolt-on node type, not a first-class topology. Weaverloop treats the *shape* of how agents talk to each other — hierarchical, sequential, hub-and-spoke, hybrid — as the core abstraction, compiled down to [Argo Workflows](https://argoproj.github.io/workflows/) running natively on Kubernetes.

## Design principles

- **Kubernetes-native, not Kubernetes-optional.** Topologies are Custom Resources; execution is real pods on a real (if local) cluster — see [../plan](../../plan) for the reasoning.
- **Don't reinvent solved infrastructure.** Argo Workflows handles pod scheduling, retries, and durable execution. Weaverloop's job is the topology-to-workflow compiler, the UI, and the model-cost router — not another DAG engine.
- **Local-first.** Designed to run comfortably on a single developer machine via [minikube](https://minikube.sigs.k8s.io/), not just in a cloud cluster.
- **Open source, Apache 2.0.** See [LICENSE](LICENSE).

## Status

Phase 0 (environment) is done — see [ROADMAP.md](ROADMAP.md) for MVP progress. Nothing topology-related is runnable yet.

## Quickstart (Phase 0: local environment)

Prerequisites, installed yourself (deliberately not scripted — see comments in `hack/*.sh` for why each one is a "bring your own" rather than an auto-install):

- [minikube](https://minikube.sigs.k8s.io/docs/start/) — `choco install minikube` (Windows), `brew install minikube` (Mac), or the [binary download](https://minikube.sigs.k8s.io/docs/start/) (anywhere `choco`/`brew` aren't available). On Windows this repo uses the **Hyper-V driver** (Docker Desktop was retired from this stack — see quirks below), which needs: Hyper-V enabled (Windows Pro/Enterprise), and your user in the local **Hyper-V Administrators** group (`Add-LocalGroupMember -Group "Hyper-V Administrators" -Member $env:USERNAME` from an elevated PowerShell, then **log out and back in** — group membership only takes effect on a fresh logon; until then every `minikube` command fails with a `Get-VM ... required permission` error even though the VM is fine). Also set `MINIKUBE_HOME=D:\minikube` (system-wide, or in your shell profile): the VM disk lives there because C: is nearly full, and all shells managing this cluster must agree on it or minikube won't find the existing profile.
- [Helm](https://helm.sh/) — `choco install kubernetes-helm` (Windows), `brew install helm` (Mac), or the [install script](https://helm.sh/docs/intro/install/#from-script) (a "no admin rights" fallback — it installs to a user-writable location on PATH)
- [Ollama](https://ollama.com/download), running as its usual background service/app
- `kubectl` — `choco install kubernetes-cli` / `brew install kubernetes-cli`, or use `minikube kubectl -- <args>` (minikube can download a matching kubectl itself)

Then, from a clean clone:

```sh
hack/dev-up.sh
```

This ensures the shared local minikube cluster is running (the *default* `minikube` profile — shared with [TrustLoop](https://github.com/devopsloop-ss/trustloop), separated by namespace, so don't delete it casually), installs Argo Workflows into it via its official Helm chart, pulls a small local model into Ollama (`llama3.2:3b` by default), and finishes by submitting a real Argo Workflow that calls that model and checking it gets a real answer back — end-to-end proof the pieces actually talk to each other, not just that each one is individually running.

Run the pieces individually if you want more control:

| Script | Does |
|---|---|
| `hack/dev-cluster.sh` | Ensure the shared default minikube cluster is up (`minikube start --driver=hyperv`, idempotent). No `delete` — the cluster is shared with TrustLoop. |
| `hack/install-argo.sh` | Install Argo Workflows via its official Helm chart (`argo/argo-helm`, pinned chart version) into the `argo` namespace. |
| `hack/pull-ollama-model.sh` | Ensure Ollama is running and has the model pulled. |
| `hack/verify.sh` | Submit `hack/workflows/ollama-smoke-test.yaml` and confirm it succeeds. |

### Phase 1: Topology/Run CRDs

The `Topology` and `Run` Custom Resource Definitions (see ROADMAP.md Phase 1) install via their own Helm chart, `charts/weaverloop/` — same "Helm, not raw `kubectl apply`" rule as Argo above (see CLAUDE.md):

```sh
helm install weaverloop charts/weaverloop
kubectl get crds | grep weaverloop.dev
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

The `Run` reconciler drives the full execution loop as of ticket #4: it resolves and validates `spec.topologyRef` (ticket #3), then compiles a `Sequential` Topology+Run pair into an Argo `Workflow` (see internal/controller/compiler.go), submits it to the `argo` namespace, and syncs the Workflow's progress back onto the Run — `status.phase` runs `Pending` → `Validating` → `Ready` → `Running` → `Succeeded`/`Failed`, with per-step phases and each step's model output landing in `status.steps` (`kubectl describe run` shows the whole story, final answer included). Everything is watch-driven, no polling: the Run's own status updates, a watch on `Topology` (so a Run self-heals once a missing/invalid `Topology` is created or fixed — including a non-`Sequential` shape being changed to `Sequential`), and a watch on the submitted Argo `Workflow` itself. Each step's pod calls the host's Ollama at `host.minikube.internal` and prints only the model's response, which Argo captures and hands to the next step as its input — real data flow, not just ordered execution. Non-`Sequential` shapes (`Hierarchical` etc.) are accepted by the CRD schema but have no compiler yet (Phase 2): a Run referencing one settles at `Failed` with a `ShapeUnsupported` condition. The `Topology` reconciler is still a stub — a `Topology` has no independent behavior of its own to reconcile (see internal/controller/topology_controller.go).

If you change `api/v1alpha1/*_types.go`, regenerate both the CRD manifests and the Helm chart copies of them with:

```sh
hack/sync-crds-to-chart.sh
```

### Windows quirks hit along the way

- **Why minikube/Hyper-V and not Docker Desktop:** Phase 0 originally ran [k3d](https://k3d.io/) on Docker Desktop's WSL2 backend, which brought a chain of Docker-Desktop-specific problems (a k3s cgroup-v1 startup incompatibility that needed a pinned older k3s image, and ultimately a Docker engine that wedged unrecoverably often enough to be retired). minikube's Hyper-V driver boots its own Linux VM with its own container runtime — no Docker Desktop, no WSL2, none of those failure modes. See `git log` on `hack/dev-cluster.sh` for the k3d-era details if you're curious.
- **Every `minikube` command failing with a Hyper-V `Get-VM ... you do not have the required permission` error:** your user isn't (effectively) in the **Hyper-V Administrators** group. Note the "effectively": membership added while you're logged in does nothing until you log out and back in, which is easy to burn time on — the error persists, the VM is actually fine, and `kubectl`/`helm` (which only speak TCP to the API server, no VM management involved) keep working the whole time. Add yourself (elevated PowerShell: `Add-LocalGroupMember -Group "Hyper-V Administrators" -Member $env:USERNAME`), then re-logon.
- **Reaching Ollama (running on the Windows host, not in the cluster) from inside an Argo Workflow pod:** use `host.minikube.internal` — `minikube start` writes this alias into the cluster's CoreDNS ConfigMap (a `hosts { <host-ip> host.minikube.internal }` block pointing at the host's IP on the Hyper-V virtual switch), so it resolves from inside pods — verified, not just from the minikube VM itself. Traffic from a pod arrives on the host's virtual-switch interface, *not* loopback, so two host-side things have to be true: Ollama must be listening on more than `127.0.0.1` (the current Ollama Windows app listens on all interfaces — check with `Get-NetTCPConnection -LocalPort 11434 -State Listen`, and set `OLLAMA_HOST=0.0.0.0` for the service if yours shows only loopback), and Windows Defender Firewall must allow inbound 11434 (the standard "allow access" prompt on Ollama's first run creates an `ollama.exe` allow rule that covers this). If `curl http://host.minikube.internal:11434/api/version` from a throwaway pod times out, those two are the places to look.
- **The Helm chart's default RBAC doesn't let workflow pods run:** unlike the upstream `quick-start-minimal` manifest (which grants the namespace's `default` ServiceAccount permission to run workflows), the `argo-workflows` Helm chart creates a dedicated `argo-workflow` ServiceAccount that's off by default (`workflow.serviceAccount.create: false`) and only wires up RBAC for the namespace(s) listed in `controller.workflowNamespaces` (default: `[default]`, not `argo`). `hack/argo-values.yaml` turns the ServiceAccount on and points `workflowNamespaces` at `argo`; every submitted Workflow (see `hack/workflows/ollama-smoke-test.yaml`) sets `spec.serviceAccountName: argo-workflow` to use it. Without both halves of this, workflow pods hang instead of completing — the emissary executor's `wait` container can't patch pod status without API access.
- **A model silently pulled/verified being the wrong one:** if your shell already has `OLLAMA_MODEL`/`OLLAMA_HOST` exported for unrelated reasons (e.g. another project's tooling), a naive `${OLLAMA_MODEL:-llama3.2:3b}` default silently defers to that ambient value instead. `hack/pull-ollama-model.sh` uses `WEAVERLOOP_OLLAMA_MODEL`/`WEAVERLOOP_OLLAMA_HOST` instead, specifically to avoid colliding with whatever else might already be set in your environment.
- **No `make` on a stock Windows/Git Bash setup:** the kubebuilder-scaffolded `Makefile` assumes `make` is on PATH, which it usually isn't on Windows (and installing it via `choco install make` needs admin rights this repo doesn't assume you have). Every `make <target>` this README/CLAUDE.md mentions has a manual equivalent — e.g. `make manifests` is `./bin/controller-gen rbac:roleName=manager-role crd webhook paths="./api/v1alpha1/..." paths="./internal/controller/..." paths="./cmd/..." output:crd:artifacts:config=config/crd/bases` (see the `MANIFEST_PATHS` comment in the Makefile) — but if you do have `make` (e.g. via WSL, or it's already on PATH), the Makefile targets work as-is.
- **`controller-gen paths="./..."` failing on Windows with `no Go files in <dir>`:** this kubebuilder layout deliberately keeps no `.go` files at the module root or directly in `api/`/`internal/` (only in their leaf subdirectories, e.g. `api/v1alpha1/`). controller-gen's package loader hard-errors on that on Windows instead of just skipping the directory like it does on Linux/Mac. The Makefile's `MANIFEST_PATHS` variable lists each leaf package directory explicitly instead of relying on a single glob, which works on every OS.
- **`go test ./internal/...` (envtest) always fails in `[AfterSuite]` with `not supported by windows`:** envtest shuts down the `etcd`/`kube-apiserver` test binaries by sending them a process signal, which Go's `os.Process.Signal` doesn't support on Windows at all (not an envtest-specific bug). The tests themselves still run and their pass/fail is meaningful — only the teardown step fails, and it can leave `etcd.exe`/`kube-apiserver.exe` processes running in Task Manager for you to end manually. This is an upstream controller-runtime/Windows limitation, not something this repo works around.
