/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"errors"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	topologyv1alpha1 "github.com/devopsloop-ss/weaverloop/api/v1alpha1"
)

// ErrUnsupportedShape is returned (wrapped, via fmt.Errorf's %w) by
// compileWorkflow when asked to compile a Topology whose spec.shape isn't
// TopologyShapeSequential. It's a distinct sentinel, rather than just a
// string error, so callers (specifically RunReconciler.submitWorkflow) can
// tell "this Topology will never compile, stop retrying and fail the Run
// now" (errors.Is match) apart from a transient problem worth retrying
// (e.g. the API server briefly unreachable while creating the Workflow) --
// see submitWorkflow's doc comment in run_controller.go.
var ErrUnsupportedShape = errors.New("only the Sequential topology shape has a compiler (see ROADMAP.md Phase 2)")

// checkShapeSupported returns nil if this compiler can compile topology's
// shape, or an ErrUnsupportedShape-wrapping error naming the offending
// shape if not. Factored out of compileWorkflow so
// RunReconciler's Failed-phase handling (run_controller.go) can ask "would
// this Topology compile now?" without actually compiling anything -- see
// the Failed case's doc comment there for the Ready<->Failed churn loop
// this prevents.
func checkShapeSupported(topology *topologyv1alpha1.Topology) error {
	if topology.Spec.Shape != topologyv1alpha1.TopologyShapeSequential {
		return fmt.Errorf("%w: topology %q has shape %q", ErrUnsupportedShape, topology.Name, topology.Spec.Shape)
	}
	return nil
}

// Defaults applied when a per-step or per-Run setting isn't specified.
// Exposed as package-level vars (rather than consts baked into
// CompileOptions' construction) purely so tests can reference the same
// values without duplicating magic strings -- production code always goes
// through CompileOptions, populated by cmd/main.go from env vars with these
// exact values as their own fallback (see main.go).
const (
	// defaultStepImage runs each compiled step's script. python:3.12-alpine
	// is used (rather than, say, curlimages/curl as the Phase 0 smoke test
	// uses) specifically because this compiler needs to parse Ollama's JSON
	// response and pull out just the "response" field -- see
	// ollamaStepScript's doc comment for why that parsing has to happen at
	// all, and why a real JSON parser (Python's stdlib json module, no
	// extra install needed) beats shell text-munging (sed/grep) for
	// correctness against arbitrary model output.
	defaultStepImage = "python:3.12-alpine"

	// defaultModel matches hack/pull-ollama-model.sh's own default, so a
	// TopologyStep that leaves agent.model empty (see AgentSpec.Model's doc
	// comment in topology_types.go, which reserves exactly this fallback
	// for the compiler) targets a model that's actually pulled by default.
	defaultModel = "llama3.2:3b"

	// defaultOllamaHost is the same host.minikube.internal alias the Phase
	// 0 smoke test uses -- minikube writes it into the cluster's CoreDNS
	// config pointing at the Windows host's IP on the Hyper-V virtual
	// switch, which is how a pod reaches the natively-running Ollama
	// process. See hack/workflows/ollama-smoke-test.yaml and the README's
	// "Windows quirks" section (Ollama must listen beyond loopback, and the
	// firewall must allow inbound 11434, for this to actually connect).
	defaultOllamaHost = "host.minikube.internal:11434"

	// defaultServiceAccountName matches the Argo Helm chart's own default
	// ServiceAccount name, turned on via hack/argo-values.yaml
	// (workflow.serviceAccount.create: true) -- see argo_types.go's
	// ServiceAccountName field comment for why a Workflow needs this at
	// all.
	defaultServiceAccountName = "argo-workflow"

	// defaultArgoNamespace is where every Weaverloop-submitted Workflow has
	// to live: hack/argo-values.yaml scopes the Argo controller's RBAC to
	// exactly this namespace (controller.workflowNamespaces), regardless of
	// which namespace the Run object that requested it lives in.
	defaultArgoNamespace = "argo"

	// defaultTTLSecondsAfterCompletion is how long a finished Workflow (and
	// its pods) stick around before Argo garbage-collects it -- long enough
	// to `kubectl describe workflow`/`kubectl logs` a completed Run's pods
	// after the fact, short enough not to accumulate indefinitely on a
	// local dev cluster. Ten minutes, vs. the Phase 0 smoke test's two --
	// a real Run's output is worth a longer inspection window than a smoke
	// test's is.
	defaultTTLSecondsAfterCompletion = int32(600)
)

// CompileOptions bundles the cluster-environment-specific settings
// compileWorkflow needs but that don't come from the Topology/Run objects
// themselves -- the same "what's specific to this dev cluster" values the
// Phase 0 scripts/manifests hardcode (host.minikube.internal, the argo-workflow
// ServiceAccount, the argo namespace). Threading them through here (rather
// than compiler.go hardcoding them directly, the way
// hack/workflows/ollama-smoke-test.yaml does) is what lets cmd/main.go
// override them via env vars without touching compiler code -- see
// NewArgoWorkflowRunnerFromEnv in argo_workflow_runner.go.
type CompileOptions struct {
	// Namespace is where the compiled Workflow object is created --
	// defaultArgoNamespace unless overridden.
	Namespace string
	// ServiceAccountName is the Workflow's spec.serviceAccountName --
	// defaultServiceAccountName unless overridden.
	ServiceAccountName string
	// OllamaHost is host:port for every step's Ollama request --
	// defaultOllamaHost unless overridden.
	OllamaHost string
	// DefaultModel is used for any TopologyStep whose agent.model is empty
	// -- defaultModel unless overridden.
	DefaultModel string
}

// withDefaults returns a copy of opts with every zero-valued field replaced
// by its package default, so callers (and tests) only need to set the
// fields they actually care about overriding.
func (opts CompileOptions) withDefaults() CompileOptions {
	if opts.Namespace == "" {
		opts.Namespace = defaultArgoNamespace
	}
	if opts.ServiceAccountName == "" {
		opts.ServiceAccountName = defaultServiceAccountName
	}
	if opts.OllamaHost == "" {
		opts.OllamaHost = defaultOllamaHost
	}
	if opts.DefaultModel == "" {
		opts.DefaultModel = defaultModel
	}
	return opts
}

// ollamaStepScript is the Python source embedded, byte-for-byte identical,
// into every compiled step's script template (argoScriptTemplate.Source).
// It's the same request shape as hack/workflows/ollama-smoke-test.yaml's
// curl call (POST /api/generate, stream: false), reimplemented in Python
// instead of curl+shell for one reason: this compiler needs to extract just
// the "response" field of Ollama's JSON reply (so it can become the *next*
// step's input, via Argo's automatic stdout-capture -- see
// argoScriptTemplate's doc comment in argo_types.go), and Python's stdlib
// `json` module parses that correctly regardless of what characters the
// model's own output happens to contain, where a shell one-liner
// (sed/grep against the raw JSON text) would break on anything containing
// an escaped quote or a newline. No extra package install is needed --
// urllib and json are both in Python's standard library, already present in
// the python:3.12-alpine image.
//
// Why env vars (WEAVERLOOP_MODEL/WEAVERLOOP_INSTRUCTIONS/WEAVERLOOP_CONTEXT), not
// Argo `{{inputs.parameters.*}}` placeholders written directly into this
// script's text: Argo's templating does a single textual substitution pass
// over every string field in a template -- including a script's Source --
// before the pod ever runs. If a TopologyStep's `instructions` (author-
// controlled) or a previous step's model-generated `context` (arbitrary,
// untrusted text neither this compiler nor the cluster operator controls)
// were substituted straight into this Python source as a quoted string
// literal, any stray quote/backslash/newline in that text would corrupt the
// script -- at best a crash, at worst a script-injection vector. Container
// env var *values*, by contrast, are opaque strings as far as Kubernetes
// and Python's os.environ are concerned -- substituting arbitrary text into
// an env var's value can't change what code runs, only what data it reads.
// See argoScriptTemplate's Env field (argo_types.go) and how compileWorkflow
// populates it below.
const ollamaStepScript = `import json
import os
import sys
import urllib.error
import urllib.request

model = os.environ["WEAVERLOOP_MODEL"]
instructions = os.environ.get("WEAVERLOOP_INSTRUCTIONS", "")
context = os.environ.get("WEAVERLOOP_CONTEXT", "")
ollama_host = os.environ["WEAVERLOOP_OLLAMA_HOST"]

# For the first step in a Sequential topology, context is Run.spec.input;
# for every later step, it's the previous step's own printed output (see
# this file's compileWorkflow) -- either way, folding it into the prompt
# alongside this step's own instructions is what makes "step N+1 receives
# step N's output" concretely true, not just "both steps happened to run".
prompt = instructions
if context:
    prompt = instructions + "\n\nInput:\n" + context

payload = json.dumps({"model": model, "prompt": prompt, "stream": False}).encode("utf-8")
req = urllib.request.Request(
    "http://" + ollama_host + "/api/generate",
    data=payload,
    headers={"Content-Type": "application/json"},
    method="POST",
)

try:
    with urllib.request.urlopen(req, timeout=300) as resp:
        body = json.load(resp)
except urllib.error.HTTPError as e:
    # A bad model name (or any other Ollama-side rejection) surfaces as a
    # non-2xx HTTP status. Printing Ollama's own error body to stderr before
    # exiting non-zero is what makes 'kubectl logs'/'argo logs' show *why*
    # this step failed, and the non-zero exit is what makes Argo mark this
    # step (and therefore the whole Workflow) Failed instead of Succeeded
    # with an empty/garbage result.
    sys.stderr.write("ollama request failed: HTTP " + str(e.code) + ": " + e.read().decode(errors="replace") + "\n")
    sys.exit(1)
except urllib.error.URLError as e:
    sys.stderr.write("could not reach ollama at " + ollama_host + ": " + str(e.reason) + "\n")
    sys.exit(1)

if "error" in body:
    # Ollama can also return HTTP 200 with an "error" field in the body
    # (observed for some failure modes) -- treated the same as an HTTPError
    # above, not silently ignored.
    sys.stderr.write("ollama returned an error: " + str(body["error"]) + "\n")
    sys.exit(1)

# Argo's script-template outputs.result is captured from this container's
# stdout verbatim, so printing *only* the model's response text (no extra
# logging, no trailing newline) is what lets the next step's 'context'
# argument reference this step's captured output and receive exactly what
# this step produced -- nothing this compiler didn't intend as data.
#
# NOTE for anyone editing this script: this whole string becomes a
# template's script.source field (see compileWorkflow), and Argo's
# templating engine textually substitutes any "{{ ... }}" sequence it finds
# in *every* string field of a template -- including this one -- before the
# pod ever runs. Never write a literal "{{ ... }}" pair anywhere in this
# script (not even in a comment): Argo doesn't know Python comment syntax,
# it will try to resolve it as a variable reference and fail the whole
# Workflow at admission/validation time if it doesn't recognize it.
sys.stdout.write(body.get("response", ""))
`

// stepTemplateName returns the Argo template (and step) name used for the
// i-th TopologyStep (0-indexed, matching topology.spec.steps order).
// Index-based rather than derived from TopologyStep.Name deliberately:
// Argo template/step names must be valid DNS-1123 subdomain segments, and a
// TopologyStep.Name is only constrained by the CRD schema to be 1-63
// non-empty characters (see topology_types.go) -- it could contain
// characters Argo would reject. Using "step-<index>" sidesteps sanitizing
// arbitrary user input into a valid Argo name entirely, while
// argoWorkflowRunner.Status (argo_workflow_runner.go) parses this same
// "step-<index>" shape back out of Argo's status.nodes to know which
// StepResult (topology-step-name-keyed, in the same order) to update.
func stepTemplateName(i int) string {
	return fmt.Sprintf("step-%d", i)
}

// workflowNameFor derives the compiled Workflow's own metadata.name
// deterministically from the Run that's submitting it, combining
// run.Name (for a human-readable prefix) with run.UID (for uniqueness --
// see below). Using a fixed, predictable name here -- rather than
// metadata.generateName, which is what a one-shot manifest like
// hack/workflows/ollama-smoke-test.yaml uses, and what an earlier version
// of this compiler used too -- is what makes ArgoWorkflowRunner.Submit
// idempotent: controller-runtime's Reconcile is only ever guaranteed
// at-least-once (a Status().Update() racing another writer can fail with a
// Conflict, and controller-runtime's generic retry-with-backoff on any
// returned error will simply call Reconcile -- and therefore Submit --
// again). With generateName, every one of those retries would have created
// a brand-new Workflow object, all but one of them orphaned; with a fixed,
// deterministic name, a retried Submit's Create instead fails with
// AlreadyExists against the *same* object it already created, which
// ArgoWorkflowRunner.Submit treats as success rather than an error -- see
// its doc comment.
//
// run.UID (not just run.Name, and not run.Namespace+run.Name) is what
// supplies the uniqueness: every Workflow this compiler ever creates lives
// in one shared namespace (opts.Namespace, always "argo" in practice --
// see CompileOptions.Namespace) regardless of which namespace the Run
// itself is in, so two Runs named identically in two different namespaces
// would otherwise collide; a Run's UID is assigned once by the API server
// at creation and is unique for the lifetime of that specific object (a
// deleted-and-recreated Run of the same name gets a new UID, and therefore
// a genuinely new Workflow name, rather than colliding with a stale
// same-named one still within its TTL).
func workflowNameFor(run *topologyv1alpha1.Run) string {
	if run.UID == "" {
		// Only reachable for a Run built directly in Go (as in
		// compiler_test.go) rather than fetched back from a real API
		// server, which always assigns a UID before this code ever runs --
		// falling back to just the name keeps compileWorkflow callable
		// without a live cluster for those tests.
		return run.Name
	}
	return fmt.Sprintf("%s-%s", run.Name, run.UID)
}

// compileWorkflow turns one sequential Topology+Run pair into a complete
// Argo Workflow object, ready to be created in the cluster. It's a pure
// function of its three inputs plus opts -- no cluster access, no
// side effects -- specifically so it can be unit-tested (compiler_test.go)
// without envtest or a real Argo installation, and so
// ArgoWorkflowRunner.Submit (argo_workflow_runner.go) can stay a thin
// wrapper: build the object here, then just Create() it.
//
// Returns ErrUnsupportedShape (wrapped) for any shape other than
// TopologyShapeSequential -- this ticket's explicit scope boundary (see
// ROADMAP.md/the ticket): Hierarchical/HubAndSpoke/Hybrid are accepted by
// the CRD schema (topology_types.go) but have no compiler yet, and this is
// where that "clear error, not a panic or silent no-op" requirement is
// actually enforced.
func compileWorkflow(run *topologyv1alpha1.Run, topology *topologyv1alpha1.Topology, opts CompileOptions) (*unstructured.Unstructured, error) {
	if err := checkShapeSupported(topology); err != nil {
		return nil, err
	}
	if len(topology.Spec.Steps) == 0 {
		// Belt-and-suspenders: the CRD schema's MinItems=1 (topology_types.go)
		// already makes this unreachable via a real API server admission,
		// but compileWorkflow is also called directly in unit tests against
		// hand-built structs that don't go through admission at all.
		return nil, fmt.Errorf("topology %q has no steps", topology.Name)
	}
	opts = opts.withDefaults()

	templates := make([]argoTemplate, 0, len(topology.Spec.Steps)+1)
	mainSteps := make([][]argoWorkflowStep, 0, len(topology.Spec.Steps))

	for i, step := range topology.Spec.Steps {
		name := stepTemplateName(i)

		model := step.Agent.Model
		if model == "" {
			model = opts.DefaultModel
		}

		// contextRef is how this step's prompt receives the previous
		// step's output (or, for the first step, the Run's own input) --
		// an Argo variable reference resolved when the *step call* in the
		// "main" template below is templated, not by this per-step
		// template itself. See ollamaStepScript's doc comment for why the
		// value flows in via an env var rather than being spliced into the
		// script text directly.
		contextRef := "{{workflow.parameters.input}}"
		if i > 0 {
			contextRef = fmt.Sprintf("{{steps.%s.outputs.result}}", stepTemplateName(i-1))
		}

		templates = append(templates, argoTemplate{
			Name: name,
			Inputs: &argoInputs{
				Parameters: []argoParameter{{Name: "model"}, {Name: "instructions"}, {Name: "context"}},
			},
			Script: &argoScriptTemplate{
				Image:   defaultStepImage,
				Command: []string{"python3"},
				Source:  ollamaStepScript,
				Env: []argoEnvVar{
					{Name: "WEAVERLOOP_MODEL", Value: "{{inputs.parameters.model}}"},
					{Name: "WEAVERLOOP_INSTRUCTIONS", Value: "{{inputs.parameters.instructions}}"},
					{Name: "WEAVERLOOP_CONTEXT", Value: "{{inputs.parameters.context}}"},
					{Name: "WEAVERLOOP_OLLAMA_HOST", Value: opts.OllamaHost},
				},
			},
		})

		// Each TopologyStep becomes its own single-entry step group
		// (`[]argoWorkflowStep` of length 1) appended in topology.spec.steps
		// order -- see argoTemplate.Steps's doc comment (argo_types.go) for
		// why that's what makes execution strictly sequential rather than
		// any steps running in parallel.
		mainSteps = append(mainSteps, []argoWorkflowStep{{
			Name:     name,
			Template: name,
			Arguments: argoArguments{
				Parameters: []argoParameter{
					{Name: "model", Value: model},
					{Name: "instructions", Value: step.Agent.Instructions},
					{Name: "context", Value: contextRef},
				},
			},
		}})
	}

	// "main" is prepended, not appended, purely so a human reading
	// `kubectl get workflow -o yaml` sees the entrypoint/overall shape
	// before the per-step implementation details -- Argo itself doesn't
	// care about template order, only about entrypoint naming one of them.
	//
	// Its outputs declaration re-exports the *last* step's captured stdout
	// as the workflow's own "result" output. This is not cosmetic: Argo
	// only instructs a script step's executor to capture stdout as
	// outputs.result if something in the Workflow references it
	// (includeScriptOutput). Every step except the last is referenced by
	// its successor's context argument; this declaration is what references
	// the last one -- without it, the final step's output (the Run's actual
	// answer) is silently dropped and Run.status.steps[last].output stays
	// empty. See argoOutputs' doc comment in argo_types.go.
	mainTemplate := argoTemplate{
		Name:  "main",
		Steps: mainSteps,
		Outputs: &argoOutputs{
			Parameters: []argoOutputParameter{{
				Name: "result",
				ValueFrom: argoValueFrom{
					Parameter: fmt.Sprintf("{{steps.%s.outputs.result}}", stepTemplateName(len(topology.Spec.Steps)-1)),
				},
			}},
		},
	}
	templates = append([]argoTemplate{mainTemplate}, templates...)

	wf := argoWorkflow{
		ObjectMeta: metav1.ObjectMeta{
			// A deterministic Name (not GenerateName, unlike
			// hack/workflows/ollama-smoke-test.yaml's own Workflow, which
			// has no such requirement) -- see workflowNameFor's doc comment
			// for why: it's what makes ArgoWorkflowRunner.Submit safe to
			// call more than once for the same Run.
			Name:      workflowNameFor(run),
			Namespace: opts.Namespace,
			Labels: map[string]string{
				// Read back by RunReconciler.workflowToRunRequests
				// (run_controller.go) to map a Workflow watch event to the
				// Run that submitted it -- necessary (rather than an
				// ownerReference) because the Workflow lives in the `argo`
				// namespace while the Run can live in any namespace, and
				// Kubernetes owner references only work within a single
				// namespace (or from a namespaced object up to a
				// cluster-scoped one) -- see run_controller.go.
				"weaverloop.dev/run":           run.Name,
				"weaverloop.dev/run-namespace": run.Namespace,
			},
		},
		Spec: argoWorkflowSpec{
			Entrypoint:         "main",
			ServiceAccountName: opts.ServiceAccountName,
			Arguments:          argoArguments{Parameters: []argoParameter{{Name: "input", Value: run.Spec.Input}}},
			Templates:          templates,
			TTLStrategy:        &argoTTLStrategy{SecondsAfterCompletion: ptrInt32(defaultTTLSecondsAfterCompletion)},
		},
	}

	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&wf)
	if err != nil {
		// Only reachable if argoWorkflow itself contains something
		// non-JSON-marshalable, which nothing in this file does -- kept as
		// a real error return (not a panic) so a future field addition
		// that breaks this fails loudly via a Failed Run, not a crashed
		// controller process.
		return nil, fmt.Errorf("converting compiled Workflow to unstructured: %w", err)
	}
	u := &unstructured.Unstructured{Object: obj}
	u.SetGroupVersionKind(workflowGVK)
	return u, nil
}

// ptrInt32 is a small helper for taking the address of an int32 literal/
// const inline (Go has no `&defaultTTLSecondsAfterCompletion` for a typed
// const expression assigned to a *int32 field), used once above.
func ptrInt32(v int32) *int32 { return &v }
