# Weaverloop Roadmap

## Architecture (settled)

- **Execution:** [Argo Workflows](https://argoproj.github.io/workflows/) on Kubernetes. Adopted, not built — pod scheduling, retries, and durable state are a solved problem; reinventing them would burn months before any agent logic exists.
- **Topology layer:** custom CRDs (`Topology`, `Run`) reconciled by a Go operator that compiles a topology definition into an Argo `Workflow` spec. This is the actual novel/differentiated part of the project.
- **Local cluster:** [minikube](https://minikube.sigs.k8s.io/) with the Hyper-V driver (originally k3d on Docker Desktop; migrated 2026-07-22 after repeated Docker Desktop engine failures — see CLAUDE.md). One shared VM (6GB/4CPU) for both Weaverloop and TrustLoop, namespace-separated — doesn't compete with GPU-bound model inference. `minikube stop/start` on demand rather than running 24/7.
- **Models:** local Ollama to start (simplest path to a running small model on a single GPU), abstracted behind an interface so remote/paid models can be swapped in later for the cost-router phase.
- **Auth:** none in the MVP. [TrustLoop](https://github.com/devopsloop-ss/trustloop) (identity/delegation substrate, separate repo) gets wired in at Phase 3 — deliberately deferred so the execution loop can be proven independently first.

## Phase 0 — Environment

- [x] Local cluster creation scripted and checked into the repo (`hack/dev-cluster.sh`) — reproducible from a clean machine. Originally a k3d-on-Docker-Desktop cluster; now ensures the shared default minikube (Hyper-V) profile is up (issue #14)
- [x] Argo Workflows installed into the cluster via its official Helm chart (`argo/argo-helm`), not raw `kubectl apply` — see CLAUDE.md
- [x] Ollama running locally (native Windows process, not containerized — see CLAUDE.md) with one small model pulled (e.g. a 7-8B instruct model that fits comfortably in 12GB VRAM) — went with `llama3.2:3b`, small enough to pull/iterate on fast; nothing stops swapping in a bigger model later
- **Done when:** a fresh clone + one script gets from nothing to "cluster up, Argo installed via Helm, Ollama answering a test prompt" — verified via `hack/dev-up.sh` end to end, including a real Argo Workflow pod calling Ollama and getting a response back (see README Quickstart)

## Phase 1 — MVP: one topology, end to end

Scope is deliberately narrow: prove the compile-and-run loop works before building breadth.

- [x] `Topology` and `Run` CRDs defined and installable via our own Helm chart (not `make install`/raw `kubectl apply` — consistent with Phase 0)
- [x] Go operator (controller-runtime) that watches `Run` objects and reconciles them
- [x] Compiler: sequential topology (only) → valid Argo `Workflow` spec, submitted to the cluster
- [x] Each topology step runs as its own pod, calls the local Ollama model, passes its output to the next step
- [ ] A sample sequential topology shipped in the repo (e.g. summarize → critique → refine, 3 steps) as a working example
- [ ] Status visible via `kubectl get run` / `kubectl describe run` — no UI yet

**MVP acceptance criteria (all must hold):**
1. `kubectl apply -f examples/sequential-example.yaml` on a fresh cluster produces a running Argo Workflow within seconds.
2. All 3 steps execute in order, each calling the local model, with step N+1 receiving step N's output.
3. Final output is retrievable via `kubectl` without reading raw Argo internals.
4. A contributor cloning the repo cold can reach "example running" in under ~15 minutes following the README alone.
5. No cloud API calls anywhere in this path — fully local.

## Phase 2 — Topology breadth + real UI

- [ ] Hierarchical (manager/workers), hub-and-spoke, and hybrid topology compilers
- [ ] Visual topology builder (web UI) — replaces hand-written YAML for authoring
- [ ] Run history / observability view

## Phase 3 — Identity & delegation

- [ ] Integrate TrustLoop: every agent pod gets a SPIFFE identity, every inter-agent handoff becomes a checked delegation, not a bare function call
- [ ] Audit trail surfaced in the UI

## Phase 4 — Cost-aware model routing

- [ ] Pluggable model backends (local Ollama + at least one paid API)
- [ ] Router: run cheap/local first, escalate to paid API only for final quality assessment or when a step is flagged as high-stakes
- [ ] Per-run cost/token reporting

## Phase 5 — Tool integrations

- [ ] Tool adapters for major OSes (Windows/macOS/Linux), starting with whatever the user's own workflows need first

## Non-goals (for now)

- Multi-tenant / hosted SaaS mode — this is a self-hosted, single-cluster tool until proven useful locally.
- Cloud-managed Kubernetes support — local minikube is the only supported target until Phase 1+ is solid.
