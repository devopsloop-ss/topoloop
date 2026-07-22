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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// See the "how this file becomes a Kubernetes CRD" note at the top of
// topology_types.go -- the same controller-gen flow applies here.

// TopologyReference identifies the Topology object a Run executes. This is
// its own struct (rather than a bare `string` field) so it has room to grow
// later -- e.g. if Runs ever need to reference a Topology in a different
// namespace -- without an incompatible schema change.
type TopologyReference struct {
	// name is the name of the Topology object, in the same namespace as
	// the Run that references it (Run is a namespaced resource -- see the
	// Run type below).
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// RunSpec defines the desired state of Run: which Topology to execute, and
// what input to hand its first step.
type RunSpec struct {
	// topologyRef points at the Topology this Run executes. The controller
	// (ticket #3) resolves this reference at reconcile time -- there is no
	// admission webhook enforcing that the referenced Topology exists yet,
	// so it's valid to create a Run before its Topology exists; it will
	// simply stay unresolved (and eventually be reported as failed/pending
	// in status) until the reference resolves.
	// +required
	TopologyRef TopologyReference `json:"topologyRef"`

	// input is the free-form text handed to the first step of the
	// topology when execution starts (e.g. the document to summarize).
	// Kept as a plain string rather than structured data for Phase 1 --
	// see ROADMAP.md's Phase 1 scope, which is one working sequential
	// example, not a general data-passing model between steps.
	// +optional
	Input string `json:"input,omitempty"`
}

// RunPhase is a coarse, human-readable summary of where a Run is in its
// lifecycle. Some of these phases are owned by this repo's own reconciler
// (ticket #3: Pending/Validating/Ready/Failed, driven entirely by whether
// spec.topologyRef resolves to a valid Topology -- no Argo interaction at
// all); the rest mirror the small state machine Argo Workflows itself uses,
// and are only ever set once ticket #4's compiler actually submits a
// Workflow on the Run's behalf (Running/Succeeded, and Failed again for a
// Workflow that fails at runtime rather than at validation time).
type RunPhase string

const (
	// RunPhasePending means the controller has observed this Run but has
	// not yet started resolving spec.topologyRef. This is the first phase
	// ticket #3's reconciler ever writes -- see its Reconcile doc comment
	// in run_controller.go for why it's a distinct, persisted step rather
	// than folded into RunPhaseValidating.
	RunPhasePending RunPhase = "Pending"

	// RunPhaseValidating means the controller is actively resolving
	// spec.topologyRef and checking that the referenced Topology is
	// well-formed (e.g. step names are unique -- see
	// TopologyStep.Name's comment in topology_types.go for why the schema
	// itself can't enforce that).
	RunPhaseValidating RunPhase = "Validating"

	// RunPhaseReady means spec.topologyRef resolved to a valid Topology.
	// This is as far as ticket #3's reconciler takes a Run on its own --
	// deliberately stopping short of RunPhaseRunning, which would imply an
	// Argo Workflow was actually submitted (ticket #4's job, not this
	// one's).
	RunPhaseReady RunPhase = "Ready"

	// RunPhaseRunning means an Argo Workflow has been submitted and is
	// still executing. Reserved for ticket #4 -- nothing in ticket #3 sets
	// this.
	RunPhaseRunning RunPhase = "Running"
	// RunPhaseSucceeded means every step completed successfully. Reserved
	// for ticket #4 -- nothing in ticket #3 sets this.
	RunPhaseSucceeded RunPhase = "Succeeded"
	// RunPhaseFailed means either spec.topologyRef failed to resolve or
	// validate (ticket #3), or, later, a submitted Argo Workflow itself
	// failed at runtime (ticket #4).
	RunPhaseFailed RunPhase = "Failed"
)

// StepResult records what happened for one Topology step during a Run.
// This scaffold ticket (#2) ships no reconciler logic that populates these
// -- that's ticket #3 -- but the field exists now so `kubectl get run` /
// `kubectl describe run` (ROADMAP.md's Phase 1 "status visible" acceptance
// criterion) has somewhere to surface per-step progress once that
// reconciler exists.
type StepResult struct {
	// name matches the TopologyStep.Name (see topology_types.go) this
	// result corresponds to.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// phase is this individual step's own lifecycle state, using the same
	// small vocabulary as the Run's overall phase.
	// +kubebuilder:validation:Enum=Pending;Validating;Ready;Running;Succeeded;Failed
	// +optional
	Phase RunPhase `json:"phase,omitempty"`

	// output is the text this step's agent produced, once it has
	// completed. For a Sequential topology, this becomes part of the next
	// step's model request (see AgentSpec.Instructions in
	// topology_types.go).
	// +optional
	Output string `json:"output,omitempty"`
}

// RunStatus defines the observed state of Run.
type RunStatus struct {
	// phase summarizes overall Run progress; see the RunPhase constants
	// above.
	// +kubebuilder:validation:Enum=Pending;Validating;Ready;Running;Succeeded;Failed
	// +optional
	Phase RunPhase `json:"phase,omitempty"`

	// workflowName is the name of the Argo Workflow object this Run was
	// compiled into and submitted as (ticket #3/#4's job). Empty until a
	// controller that actually does that submission exists and runs.
	// +optional
	WorkflowName string `json:"workflowName,omitempty"`

	// steps reports per-step progress and output, ordered the same way as
	// the referenced Topology's spec.steps.
	// +optional
	// +listType=atomic
	Steps []StepResult `json:"steps,omitempty"`

	// startTime is when the controller first began executing this Run
	// (i.e. when it submitted the underlying Argo Workflow).
	// +optional
	StartTime *metav1.Time `json:"startTime,omitempty"`

	// completionTime is when the Run reached a terminal phase (Succeeded
	// or Failed).
	// +optional
	CompletionTime *metav1.Time `json:"completionTime,omitempty"`

	// observedGeneration is the .metadata.generation the controller last
	// finished reconciling -- see the identical field on TopologyStatus
	// for why this matters.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// conditions represent the current state of the Run resource.
	// Each condition has a unique type and reflects the status of a specific aspect of the resource.
	//
	// Standard condition types include:
	// - "Available": the resource is fully functional
	// - "Progressing": the resource is being created or updated
	// - "Degraded": the resource failed to reach or maintain its desired state
	//
	// The status of each condition is one of True, False, or Unknown.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Topology",type=string,JSONPath=`.spec.topologyRef.name`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`

// Run is the Schema for the runs API. A Run is a single submission of a
// Topology for actual execution -- this is the object a real reconciler
// (ticket #3) watches and drives: resolving spec.topologyRef, compiling it
// to an Argo Workflow (ticket #4), submitting that Workflow, and reflecting
// its progress back into status as the Workflow runs.
type Run struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Run
	// +required
	Spec RunSpec `json:"spec"`

	// status defines the observed state of Run
	// +optional
	Status RunStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// RunList contains a list of Run
type RunList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Run `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &Run{}, &RunList{})
		return nil
	})
}
