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
	"context"

	topologyv1alpha1 "github.com/devopsloop-ss/weaverloop/api/v1alpha1"
)

// WorkflowRunner is the seam between RunReconciler's state machine
// (run_controller.go) and Argo Workflows. It exists as an interface --
// rather than RunReconciler calling ArgoWorkflowRunner's methods directly
// -- for one reason: envtest (internal/controller/suite_test.go) boots a
// real kube-apiserver + etcd but installs only *this repo's* CRDs
// (testEnv.CRDDirectoryPaths points at config/crd/bases, which has no
// argoproj.io/v1alpha1 Workflow definition -- Argo's CRDs come from its own
// Helm chart, installed only in the real minikube dev cluster). Without
// this seam, every envtest-based test of the Ready->Running->Succeeded/
// Failed state machine would need a real Workflow CRD registered in
// envtest just to exercise Go logic that doesn't care what the Workflow
// object's *schema* is, only what phase/outputs it reports. Tests
// (run_controller_test.go) inject a fake implementation instead; production
// wiring (cmd/main.go) injects ArgoWorkflowRunner (argo_workflow_runner.go),
// which talks to the real cluster. The live end-to-end proof that
// ArgoWorkflowRunner itself actually compiles+submits+reads real Workflow
// objects correctly comes from manual verification against the shared
// minikube dev cluster, not envtest -- see the PR description.
type WorkflowRunner interface {
	// Submit compiles topology+run (see compileWorkflow) and creates the
	// resulting Workflow in the cluster, returning the created Workflow's
	// name (deterministic per Run -- see workflowNameFor's doc comment in
	// compiler.go for why it's a fixed name rather than
	// metadata.generateName, and how that makes a retried Submit idempotent).
	//
	// A non-nil error here is always meant to be treated as transient by
	// the caller (RunReconciler.submitWorkflow) -- e.g. the API server
	// briefly unreachable -- *except* when it wraps ErrUnsupportedShape,
	// which is deterministic (this Topology's shape will never compile) and
	// should fail the Run immediately instead of retrying forever. Callers
	// distinguish the two with errors.Is(err, ErrUnsupportedShape).
	Submit(ctx context.Context, run *topologyv1alpha1.Run, topology *topologyv1alpha1.Topology) (workflowName string, err error)

	// Status fetches the current state of a previously-submitted workflow
	// by name (always in the fixed Argo namespace the runner was
	// constructed with -- see ArgoWorkflowRunner.Namespace). found is false
	// (with a nil error) if the Workflow no longer exists -- e.g. deleted
	// out-of-band -- which callers should treat as a definite "this Run's
	// workflow is gone" verdict, not something worth retrying. A non-nil
	// error means a genuine, likely-transient problem reaching the API
	// server.
	Status(ctx context.Context, workflowName string) (report WorkflowReport, found bool, err error)
}

// WorkflowReport summarizes one point-in-time read of a Workflow's status,
// translated into Weaverloop's own small vocabulary (topologyv1alpha1.RunPhase)
// so RunReconciler never has to know Argo's own phase strings
// (Pending/Running/Succeeded/Failed/Error) -- see mapWorkflowPhase in
// argo_workflow_runner.go for that translation.
type WorkflowReport struct {
	// Phase is always one of RunPhaseRunning, RunPhaseSucceeded, or
	// RunPhaseFailed -- never any of the pre-submission phases, since a
	// WorkflowReport only exists once a Workflow has actually been
	// submitted.
	Phase topologyv1alpha1.RunPhase

	// Message is a human-readable summary of *why* Phase is what it is --
	// most useful (and populated) for RunPhaseFailed, so `kubectl describe
	// run` can show something more specific than just "Failed".
	Message string

	// Steps carries per-TopologyStep progress/output updates, keyed by
	// index into topology.spec.steps (and therefore into
	// Run.status.steps, populated in the same order at submission time --
	// see RunReconciler.submitWorkflow). Only steps Argo has actually
	// started are present; a step Argo hasn't reached yet simply has no
	// entry here, leaving its earlier-written Run.status.steps[i] (Pending)
	// untouched.
	Steps []WorkflowStepUpdate
}

// WorkflowStepUpdate is one step's worth of the translation described on
// WorkflowReport.Steps.
type WorkflowStepUpdate struct {
	// Index into topology.spec.steps / Run.status.steps -- see
	// WorkflowReport.Steps.
	Index int
	// Phase is one of the RunPhase values valid for StepResult.Phase (see
	// its +kubebuilder:validation:Enum in run_types.go): Pending, Running,
	// Succeeded, or Failed.
	Phase topologyv1alpha1.RunPhase
	// Output is this step's captured stdout (Argo's outputs.result) once
	// it has produced any -- empty until then.
	Output string
}
