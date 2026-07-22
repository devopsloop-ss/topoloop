# Topoloop — Repo Rules

Supplements the workspace-root `CLAUDE.md` (loaded automatically as ancestor context — open-source-only, resourcing, journaling policy all apply here too). This file only holds what's specific to *this* repo.

## Stack

- **Go.** Kubernetes tooling is idiomatically Go (kubebuilder/controller-runtime for the operator); this is also a deliberate learning choice, not just a technical one.
- **Comment thoroughly.** Unlike the usual "comment only the non-obvious why" default, this repo's explicit purpose includes the user *learning* how it works. Explain what non-trivial Kubernetes/Go/Argo mechanisms are doing and why, not just the business logic — a future reader (the user, relearning their own code) should be able to follow the implementation, not just use it.
- **Argo Workflows underneath.** Do not build a custom scheduler/execution engine — compile `Topology`/`Run` CRDs to Argo Workflow specs instead. See [ROADMAP.md](ROADMAP.md) for why.

## Local dev target

- k3d on Docker Desktop, not kind (kind is for CI compatibility testing, not a daily-driver local cluster — see `plan/products/topoloop/v1-overview.md` in the private planning repo for the resource-usage reasoning).
- MVP has no UI — YAML + `kubectl` only. Don't build UI scaffolding before the MVP execution loop works end to end.

## Working a ticket

Work happens across multiple sessions: a separate "orchestrator" session tracks the [project board](https://github.com/orgs/devopsloop-ss/projects/1) and reviews results; each ticket gets worked in its own session, scoped to just that ticket. Use `hack/ticket.sh` rather than raw `gh` calls — it keeps the board in sync:

1. `hack/ticket.sh start <n>` — shows the ticket (cross-reference [ROADMAP.md](ROADMAP.md) for which phase it's in), creates the branch, and moves the board card to In Progress.
2. Implement only what the ticket covers — resist scope creep into other open tickets even if related.
3. Commit referencing the issue (e.g. `Refs #<n>`).
4. `hack/ticket.sh submit` — opens a PR with `Closes #<n>` so the issue auto-closes on merge (issue number is inferred from the branch).
5. **Don't merge your own PR.** Leave that for the orchestrator session/user to review — that review is the whole point of the split.

`hack/ticket.sh board` gives a quick text status count without leaving the terminal.
