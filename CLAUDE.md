# Topoloop — Repo Rules

Supplements the workspace-root `CLAUDE.md` (loaded automatically as ancestor context — open-source-only, resourcing, journaling policy all apply here too). This file only holds what's specific to *this* repo.

## Stack

- **Go.** Kubernetes tooling is idiomatically Go (kubebuilder/controller-runtime for the operator); this is also a deliberate learning choice, not just a technical one.
- **Comment thoroughly.** Unlike the usual "comment only the non-obvious why" default, this repo's explicit purpose includes the user *learning* how it works. Explain what non-trivial Kubernetes/Go/Argo mechanisms are doing and why, not just the business logic — a future reader (the user, relearning their own code) should be able to follow the implementation, not just use it.
- **Argo Workflows underneath.** Do not build a custom scheduler/execution engine — compile `Topology`/`Run` CRDs to Argo Workflow specs instead. See [ROADMAP.md](ROADMAP.md) for why.

## Local dev target

- k3d on Docker Desktop, not kind (kind is for CI compatibility testing, not a daily-driver local cluster — see `plan/products/topoloop/v1-overview.md` in the private planning repo for the resource-usage reasoning).
- MVP has no UI — YAML + `kubectl` only. Don't build UI scaffolding before the MVP execution loop works end to end.
