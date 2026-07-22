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

Nothing runnable yet — this repo currently holds the plan. Follow [ROADMAP.md](ROADMAP.md) for MVP progress.
