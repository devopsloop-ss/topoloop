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

// A note on how this file becomes a Kubernetes CRD:
//
// This is a plain Go struct file -- there's no Kubernetes-specific magic in
// the Go compiler itself. What makes it a Custom Resource Definition is
// `controller-gen` (invoked via `make manifests`/`make generate`), a code
// generator that statically parses this file, reads the "+kubebuilder:..."
// comment markers below, and emits two things from them:
//   1. `zz_generated.deepcopy.go` -- DeepCopy()/DeepCopyObject() methods
//      required by client-go's runtime.Object interface (every type stored
//      in the API server needs to be safely copyable).
//   2. `config/crd/bases/*.yaml` -- an OpenAPI v3 schema describing this
//      struct, wrapped in a CustomResourceDefinition object, which is what
//      actually gets installed into the cluster (via our Helm chart) so the
//      API server knows about `Topology` as a kind it can store and serve.
// Nothing here is enforced by Go's type system at runtime -- the OpenAPI
// schema controller-gen derives from these markers is what the API server
// uses to validate/reject a `kubectl apply` before it's ever persisted.

// TopologyShape identifies the overall pattern a Topology's steps are
// arranged in. Only TopologyShapeSequential has a working compiler as of
// Phase 1 (see ROADMAP.md) -- the others are accepted here so a Topology's
// *intended* shape can be captured today, but the controller (ticket #3)
// and the topology-to-Argo-Workflow compiler (ticket #4) only know how to
// execute Sequential for now. Using a named string type (rather than a bare
// `string` field) plus the `+kubebuilder:validation:Enum` marker on the
// field below is what makes the API server reject any other value at
// admission time, before a reconciler ever sees it.
type TopologyShape string

const (
	// TopologyShapeSequential runs each step strictly after the previous
	// one, in list order, feeding step N's output into step N+1. The only
	// shape wired up to an actual compiler in Phase 1.
	TopologyShapeSequential TopologyShape = "Sequential"

	// TopologyShapeHierarchical is a manager/workers arrangement: reserved
	// for Phase 2 (ROADMAP.md), not compiled by anything yet.
	TopologyShapeHierarchical TopologyShape = "Hierarchical"

	// TopologyShapeHubAndSpoke routes every step through a central
	// coordinator step: reserved for Phase 2, not compiled by anything yet.
	TopologyShapeHubAndSpoke TopologyShape = "HubAndSpoke"

	// TopologyShapeHybrid mixes the other shapes within one topology:
	// reserved for Phase 2, not compiled by anything yet.
	TopologyShapeHybrid TopologyShape = "Hybrid"
)

// AgentSpec describes the single model-calling "agent" that runs inside one
// TopologyStep's pod. It's deliberately small: this scaffold ticket (#2)
// only needs a schema that can *hold* the information a step requires --
// ticket #4 (the topology-to-Argo-Workflow compiler) is what actually turns
// an AgentSpec into a real pod spec that calls Ollama and does something
// with the result.
type AgentSpec struct {
	// model is the name of the model this agent calls, e.g. "llama3.2:3b".
	// It must already be pulled in the target Ollama instance -- see
	// hack/pull-ollama-model.sh. Left empty, the compiler is expected to
	// fall back to a cluster-wide default model; that fallback isn't
	// implemented by this scaffold ticket, only reserved as a valid state.
	// +optional
	Model string `json:"model,omitempty"`

	// instructions is the task-specific prompt this step's agent should
	// act on, e.g. "Summarize the input text in 3 bullet points." The
	// compiler (ticket #4) is responsible for combining this with the
	// previous step's output (for Sequential topologies, step N's output
	// becomes part of step N+1's model request) into whatever request
	// shape the model backend expects.
	// +kubebuilder:validation:MinLength=1
	Instructions string `json:"instructions"`
}

// TopologyStep is a single node in a Topology's graph of agents.
type TopologyStep struct {
	// name identifies this step within its Topology. Must be unique among
	// all steps in the same Topology's spec.steps list -- enforcing that
	// uniqueness is left to the controller (ticket #3) or a future
	// validating webhook, not this schema: OpenAPI/CRD validation markers
	// have no way to express "unique among siblings in a list", only
	// per-field constraints like length.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// agent is the model-calling agent that executes for this step.
	Agent AgentSpec `json:"agent"`

	// dependsOn names other steps in this same Topology that must complete
	// before this one starts. Reserved for the Hierarchical/HubAndSpoke/
	// Hybrid compilers (Phase 2) which need an explicit dependency graph
	// rather than a flat order. Sequential topologies (the only shape
	// compiled today) ignore this field entirely and use list order
	// instead -- leave it unset for a Sequential Topology.
	// +optional
	// +listType=set
	DependsOn []string `json:"dependsOn,omitempty"`
}

// TopologySpec defines the desired state of Topology: which overall shape
// its agents are arranged in, and what each step in that arrangement does.
type TopologySpec struct {
	// shape is the overall pattern the steps are arranged in. Only
	// "Sequential" has a working compiler as of Phase 1 -- see the
	// TopologyShape constants above and ROADMAP.md for the rest.
	// +kubebuilder:validation:Enum=Sequential;Hierarchical;HubAndSpoke;Hybrid
	Shape TopologyShape `json:"shape"`

	// steps is the list of agent steps that make up this topology. For a
	// Sequential Topology (the only shape a Run can actually execute as of
	// Phase 1), list order *is* execution order: steps[0] runs first, its
	// output feeds steps[1], and so on -- see ROADMAP.md's Phase 1
	// acceptance criteria.
	// +kubebuilder:validation:MinItems=1
	Steps []TopologyStep `json:"steps"`
}

// TopologyStatus defines the observed state of Topology.
//
// This scaffold ticket (#2) doesn't ship a reconciler that writes to any of
// these fields -- that's ticket #3. They exist now so the CRD's schema
// (and any client code generated against it) doesn't need to change shape
// later; a stub reconciler leaves status untouched.
type TopologyStatus struct {
	// observedGeneration is the .metadata.generation the controller last
	// finished reconciling. Comparing it to the live .metadata.generation
	// lets a client tell whether status reflects the most recent spec edit
	// or is still stale from before it. This is a standard Kubernetes API
	// convention, not Weaverloop-specific.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// conditions represent the current state of the Topology resource.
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
// +kubebuilder:printcolumn:name="Shape",type=string,JSONPath=`.spec.shape`

// Topology is the Schema for the topologies API. It describes the *shape*
// of an agentic workflow (sequential, hierarchical, hub-and-spoke, hybrid)
// and the steps/agents involved -- it does not, by itself, run anything. A
// Run (see run_types.go) references a Topology by name to actually execute
// it.
type Topology struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Topology
	// +required
	Spec TopologySpec `json:"spec"`

	// status defines the observed state of Topology
	// +optional
	Status TopologyStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// TopologyList contains a list of Topology
type TopologyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Topology `json:"items"`
}

func init() {
	// SchemeBuilder.Register queues this function to run when AddToScheme
	// (declared in groupversion_info.go) is called. Registering the Go
	// type against the scheme is what lets controller-runtime's client
	// marshal/unmarshal Topology objects to/from JSON when talking to the
	// API server, and is separate from (but works alongside) the OpenAPI
	// schema the API server itself uses for admission-time validation.
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &Topology{}, &TopologyList{})
		return nil
	})
}
