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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// This file defines a deliberately tiny, hand-written subset of the real
// Argo Workflows v1alpha1 API types -- just enough fields to build the one
// shape of Workflow this ticket's compiler produces (a linear `steps`
// template calling one `script` step after another).
//
// Why hand-roll instead of importing github.com/argoproj/argo-workflows/v3?
// That module is the *entire* Argo Workflows controller/CLI/server codebase
// -- importing even its `pkg/apis/workflow/v1alpha1` package drags in a
// large transitive dependency tree (its own protobuf/grpc/OpenAPI generated
// code, etc.) for what this repo needs: a handful of fields on one CRD.
// Since a Workflow is "just another Kubernetes object" (CLAUDE.md's own
// framing -- Argo Workflows is adopted infrastructure, not something this
// repo reimplements), the actual submission path in
// argo_workflow_runner.go doesn't even use these structs directly against
// a typed client: they exist purely so compileWorkflow (this file's
// counterpart, compiler.go) can build a Workflow with normal, type-checked
// Go struct literals instead of hand-assembling map[string]interface{}, and
// are converted to unstructured.Unstructured (via
// runtime.DefaultUnstructuredConverter) right before being handed to the
// API server -- which validates the *real* schema at admission time
// regardless of what Go type produced the JSON. A typo'd/missing field
// here would be caught by that admission-time validation (or by live
// verification), not by anything Go's compiler can check for us -- these
// structs are a convenience, not a source of correctness.
//
// Field/JSON-tag names below match the upstream Argo Workflow CRD schema
// exactly (see https://argoproj.github.io/argo-workflows/fields/) so the
// resulting object is a valid Workflow, not a Weaverloop invention.

// workflowGVK identifies the argoproj.io/v1alpha1 Workflow CustomResource
// -- installed into the cluster by Argo's own Helm chart (see
// hack/install-argo.sh), not by anything in this repo. Building
// unstructured.Unstructured objects against this GVK is what lets this
// controller create/get/watch Workflows without needing Argo's Go types (or
// Argo's generated Scheme) registered anywhere -- controller-runtime's
// client and cache both work against arbitrary GVKs via the API server's
// discovery/OpenAPI info, not just types compiled into this binary.
var workflowGVK = schema.GroupVersionKind{
	Group:   "argoproj.io",
	Version: "v1alpha1",
	Kind:    "Workflow",
}

// argoWorkflow is the top-level object compileWorkflow builds. Its shape
// mirrors a normal Kubernetes object (TypeMeta/ObjectMeta/Spec) even though
// it's never registered with a runtime.Scheme -- see workflowGVK's comment.
type argoWorkflow struct {
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              argoWorkflowSpec `json:"spec"`
}

// argoWorkflowSpec is the subset of Workflow.spec this compiler populates.
type argoWorkflowSpec struct {
	// Entrypoint names the template (below) execution starts from -- always
	// "main" for a compiled Weaverloop Workflow, see compiler.go.
	Entrypoint string `json:"entrypoint"`

	// ServiceAccountName must be set to the Argo Helm chart's dedicated
	// "argo-workflow" ServiceAccount (see hack/argo-values.yaml and
	// hack/workflows/ollama-smoke-test.yaml for why -- the namespace's bare
	// `default` ServiceAccount can't patch pod status, so workflow pods
	// would hang instead of completing without this).
	ServiceAccountName string `json:"serviceAccountName,omitempty"`

	// Arguments carries the Run's input text into the workflow as a
	// top-level parameter (`{{workflow.parameters.input}}`), referenced by
	// the first step's `context` argument in the generated `main` template
	// -- see compiler.go.
	Arguments argoArguments `json:"arguments,omitempty"`

	// Templates holds one "main" steps-template (the sequential chain) plus
	// one script-template per TopologyStep -- see compiler.go's
	// compileWorkflow for how these are built.
	Templates []argoTemplate `json:"templates"`

	// TTLStrategy garbage-collects the Workflow object (and its pods) a
	// while after it finishes, the same "don't accumulate clutter forever"
	// reasoning as hack/workflows/ollama-smoke-test.yaml -- given a longer
	// window here since a real Run's output is worth being able to inspect
	// after the fact (`argo get`/`kubectl describe workflow`), not just
	// smoke-test noise.
	TTLStrategy *argoTTLStrategy `json:"ttlStrategy,omitempty"`
}

// argoTTLStrategy mirrors Workflow.spec.ttlStrategy.
type argoTTLStrategy struct {
	SecondsAfterCompletion *int32 `json:"secondsAfterCompletion,omitempty"`
}

// argoArguments mirrors the small piece of Workflow's Arguments type this
// compiler needs -- just a flat list of string parameters, no artifacts.
type argoArguments struct {
	Parameters []argoParameter `json:"parameters,omitempty"`
}

// argoParameter mirrors one entry of Arguments.parameters or a template's
// Inputs.parameters. `Value` is omitted (left as a bare declaration, no
// default) when this struct is used to *declare* a template input -- see
// argoInputs -- and populated when it's used to *pass* an argument at a
// step call site -- see argoWorkflowStep.
type argoParameter struct {
	Name  string `json:"name"`
	Value string `json:"value,omitempty"`
}

// argoTemplate mirrors the one-of union Workflow templates actually are in
// the real API (a template is exactly one of Steps/DAG/Container/Script/
// etc.) -- this compiler only ever populates Steps (for "main") xor Script
// (for a per-TopologyStep template), never both on the same template.
type argoTemplate struct {
	Name string `json:"name"`

	// Inputs declares the parameters a script-template expects its caller
	// (a argoWorkflowStep in the "main" template) to supply. Only set on
	// per-step templates, not on "main" itself.
	Inputs *argoInputs `json:"inputs,omitempty"`

	// Outputs declares the parameters a template exports back out. Only set
	// on "main", to re-export the final step's result -- see argoOutputs'
	// doc comment for why this is load-bearing (it's what makes Argo
	// capture the last step's stdout at all), not just cosmetic.
	Outputs *argoOutputs `json:"outputs,omitempty"`

	// Steps is a *sequence of parallel groups*: the outer slice is
	// execution order, each inner slice is a group that would run in
	// parallel if it had more than one entry. This compiler only ever
	// emits single-entry inner slices -- one group per TopologyStep, in
	// topology.spec.steps order -- which is exactly what makes the
	// resulting Workflow execute strictly sequentially. Only set on the
	// "main" template.
	Steps [][]argoWorkflowStep `json:"steps,omitempty"`

	// Script is the actual pod-spec-shaped work a per-TopologyStep
	// template does: run one interpreter command against one embedded
	// script body, in one container. Only set on per-step templates.
	Script *argoScriptTemplate `json:"script,omitempty"`
}

// argoInputs mirrors Template.inputs -- the parameters a template declares
// it needs from whoever calls it.
type argoInputs struct {
	Parameters []argoParameter `json:"parameters,omitempty"`
}

// argoOutputs mirrors Template.outputs -- the parameters a template exports
// to whoever called it. Only used on the "main" template, to re-export the
// *last* step's captured stdout as the workflow's own top-level output --
// which matters for more than presentation: Argo's controller only tells a
// script step's executor to capture stdout as outputs.result at all
// (includeScriptOutput) if something else in the Workflow actually
// *references* that step's result. Steps 0..N-1 are each referenced by
// their successor's `context` argument, but nothing references the final
// step's result unless this declaration does -- without it, the last step's
// output (the Run's actual answer) is silently discarded by Argo and
// Run.status.steps[last].output stays empty. Caught during live
// verification on the minikube cluster, not by envtest -- exactly the kind
// of behavior the WorkflowRunner seam's doc comment warns can only be
// proven against real Argo.
type argoOutputs struct {
	Parameters []argoOutputParameter `json:"parameters,omitempty"`
}

// argoOutputParameter mirrors one entry of Template.outputs.parameters: a
// named value lifted from somewhere else (here, always a
// `{{steps.<name>.outputs.result}}` reference -- see argoValueFrom).
type argoOutputParameter struct {
	Name      string        `json:"name"`
	ValueFrom argoValueFrom `json:"valueFrom"`
}

// argoValueFrom mirrors the small piece of Argo's ValueFrom union this
// compiler needs: sourcing an output parameter's value from another
// template variable reference.
type argoValueFrom struct {
	Parameter string `json:"parameter"`
}

// argoWorkflowStep mirrors one entry inside a Steps group: "call this other
// template, with these arguments". Name is this step's own identity within
// the "main" template -- it's what `{{steps.<name>.outputs.result}}`
// (referenced by the *next* step's `context` argument, see compiler.go)
// resolves against, separately from which Template it happens to invoke.
type argoWorkflowStep struct {
	Name      string        `json:"name"`
	Template  string        `json:"template"`
	Arguments argoArguments `json:"arguments,omitempty"`
}

// argoScriptTemplate mirrors Template.script: like Template.container, but
// Argo additionally captures whatever the container writes to stdout
// (up to the last 256KiB) as this step's `outputs.result` -- no explicit
// output-parameter/artifact wiring needed, *provided* something in the
// Workflow actually references that result (see argoOutputs' doc comment
// for the includeScriptOutput subtlety this implies for the final step).
// That's the exact mechanism compiler.go relies on to hand step N's output
// to step N+1: see the ollamaStepScript doc comment for why the script
// prints *only* the model's response text and nothing else.
type argoScriptTemplate struct {
	Image   string       `json:"image"`
	Command []string     `json:"command"`
	Source  string       `json:"source"`
	Env     []argoEnvVar `json:"env,omitempty"`
}

// argoEnvVar mirrors a plain Kubernetes container env var
// (corev1.EnvVar's Name/Value fields). Used instead of interpolating
// `{{inputs.parameters.*}}` directly into the script `Source` string -- see
// the "why env vars, not string interpolation into source" note in
// compiler.go -- so arbitrary step instructions/output text can never
// corrupt the embedded Python script's syntax.
type argoEnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value,omitempty"`
}
