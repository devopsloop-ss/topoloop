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
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	topologyv1alpha1 "github.com/devopsloop-ss/weaverloop/api/v1alpha1"
)

// ArgoWorkflowRunner is the production WorkflowRunner (see
// workflow_runner.go): it compiles a Workflow via compileWorkflow and
// creates/reads it in the real cluster through a normal controller-runtime
// client, treating argoproj.io/v1alpha1 Workflow purely as unstructured
// data -- see workflowGVK's doc comment in argo_types.go for why no Argo Go
// types or Scheme registration are needed for this to work.
type ArgoWorkflowRunner struct {
	// Client is the manager's own client (mgr.GetClient()) -- the same one
	// RunReconciler already embeds for Run/Topology access. It works
	// against Workflow objects too because controller-runtime's client
	// dispatches purely on the GroupVersionKind set on the object being
	// passed in, not on anything registered in a Scheme, when that object
	// is an *unstructured.Unstructured.
	Client client.Client

	// Options are the same environment-specific values compileWorkflow
	// needs (see CompileOptions) -- stored here so Status
	// (which only needs Namespace) and Submit (which needs all of them)
	// share one source of truth, set once at construction (see
	// cmd/main.go).
	Options CompileOptions
}

// NewArgoWorkflowRunnerFromEnv builds an ArgoWorkflowRunner from the
// WEAVERLOOP_ARGO_NAMESPACE / WEAVERLOOP_ARGO_SERVICE_ACCOUNT /
// WEAVERLOOP_OLLAMA_HOST / WEAVERLOOP_DEFAULT_MODEL environment variables,
// falling back to CompileOptions.withDefaults' package defaults for
// whichever are unset -- called once from cmd/main.go at manager startup.
//
// The WEAVERLOOP_ prefix (rather than, say, plain OLLAMA_HOST) follows the
// same reasoning hack/pull-ollama-model.sh's README section documents for
// WEAVERLOOP_OLLAMA_MODEL/WEAVERLOOP_OLLAMA_HOST there: an ambient OLLAMA_HOST
// already exported in a developer's shell for unrelated tooling shouldn't
// silently redirect where this controller submits real cluster workloads.
func NewArgoWorkflowRunnerFromEnv(c client.Client) *ArgoWorkflowRunner {
	return &ArgoWorkflowRunner{
		Client: c,
		Options: CompileOptions{
			Namespace:          os.Getenv("WEAVERLOOP_ARGO_NAMESPACE"),
			ServiceAccountName: os.Getenv("WEAVERLOOP_ARGO_SERVICE_ACCOUNT"),
			OllamaHost:         os.Getenv("WEAVERLOOP_OLLAMA_HOST"),
			DefaultModel:       os.Getenv("WEAVERLOOP_DEFAULT_MODEL"),
		},
	}
}

// Submit implements WorkflowRunner.
func (r *ArgoWorkflowRunner) Submit(ctx context.Context, run *topologyv1alpha1.Run, topology *topologyv1alpha1.Topology) (string, error) {
	wf, err := compileWorkflow(run, topology, r.Options)
	if err != nil {
		// Includes the ErrUnsupportedShape case -- deliberately not
		// wrapped further here, so RunReconciler.submitWorkflow's
		// errors.Is(err, ErrUnsupportedShape) check still matches.
		return "", err
	}
	if err := r.Client.Create(ctx, wf); err != nil {
		if apierrors.IsAlreadyExists(err) {
			// Submit is only guaranteed at-least-once, not exactly-once:
			// controller-runtime retries a Reconcile call that returns any
			// error, including a Status().Update() Conflict caused by
			// something racing this very submission (see
			// workflowNameFor's doc comment in compiler.go for the full
			// story) -- which means Submit can genuinely be called more
			// than once for what is, logically, the same submission. Since
			// compileWorkflow gives every Workflow for a given Run the same
			// deterministic name, a repeat Create hitting AlreadyExists
			// means "this exact Workflow was already created by an earlier
			// attempt" -- a successful outcome, not a real error -- rather
			// than the old metadata.generateName-based design, where every
			// retry silently created a brand-new, orphaned Workflow object.
			return wf.GetName(), nil
		}
		return "", fmt.Errorf("creating Argo Workflow: %w", err)
	}
	// Create populates wf's metadata (including any server defaulting)
	// back onto the same object it was given -- standard controller-runtime
	// client behavior, true for unstructured.Unstructured the same as for
	// typed objects.
	return wf.GetName(), nil
}

// Status implements WorkflowRunner.
func (r *ArgoWorkflowRunner) Status(ctx context.Context, workflowName string) (WorkflowReport, bool, error) {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(workflowGVK)
	err := r.Client.Get(ctx, client.ObjectKey{Namespace: r.Options.withDefaults().Namespace, Name: workflowName}, u)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return WorkflowReport{}, false, nil
		}
		return WorkflowReport{}, false, fmt.Errorf("getting Argo Workflow %q: %w", workflowName, err)
	}

	argoPhase, _, _ := unstructured.NestedString(u.Object, "status", "phase")
	message, _, _ := unstructured.NestedString(u.Object, "status", "message")
	nodes, _, _ := unstructured.NestedMap(u.Object, "status", "nodes")

	steps, failureDetail := extractStepUpdates(nodes)
	phase := mapWorkflowPhase(argoPhase)

	if phase == topologyv1alpha1.RunPhaseFailed && message == "" {
		// Argo doesn't always populate the workflow-level status.message on
		// failure (e.g. when a single step's container exits non-zero, as
		// opposed to a workflow-level error like a template validation
		// failure) -- falling back to the first failed step's own node
		// message means `kubectl describe run` still shows something
		// actionable ("step-1: ollama request failed: HTTP 404: ...")
		// instead of a bare "Failed".
		message = failureDetail
	}

	return WorkflowReport{Phase: phase, Message: message, Steps: steps}, true, nil
}

// mapWorkflowPhase translates Argo's own workflow-level phase strings (see
// https://argoproj.github.io/argo-workflows/fields/#workflowphase) into
// Weaverloop's RunPhase vocabulary. Argo's "" and "Pending" both mean
// "created but not yet actually running any step container" -- mapped to
// RunPhaseRunning rather than introducing a distinction Run.status.phase's
// CRD-validated enum (run_types.go) doesn't have room for; the Run only
// reaches this code path (RunReconciler's `case RunPhaseRunning`) after
// already being set to Running at submission time, so "still not started"
// and "actively running" both correctly read as Running from a Run's
// perspective.
func mapWorkflowPhase(argoPhase string) topologyv1alpha1.RunPhase {
	switch argoPhase {
	case "Succeeded":
		return topologyv1alpha1.RunPhaseSucceeded
	case "Failed", "Error":
		return topologyv1alpha1.RunPhaseFailed
	default: // "", "Pending", "Running", or anything unrecognized
		return topologyv1alpha1.RunPhaseRunning
	}
}

// mapNodePhase is mapWorkflowPhase's counterpart for one individual node in
// status.nodes -- used for StepResult.Phase, whose CRD-validated enum
// (run_types.go) is the same RunPhase vocabulary as the top-level Run.
func mapNodePhase(argoPhase string) topologyv1alpha1.RunPhase {
	switch argoPhase {
	case "Succeeded":
		return topologyv1alpha1.RunPhaseSucceeded
	case "Failed", "Error", "Omitted":
		return topologyv1alpha1.RunPhaseFailed
	case "Running":
		return topologyv1alpha1.RunPhaseRunning
	default: // "Pending", or anything unrecognized
		return topologyv1alpha1.RunPhasePending
	}
}

// extractStepUpdates walks a Workflow's status.nodes (already decoded to a
// plain map[string]interface{} by unstructured.NestedMap) and picks out
// exactly the nodes that correspond to one of this compiler's per-step
// templates -- see stepTemplateName in compiler.go for the "step-<index>"
// naming this matches back against. Every other node status.nodes contains
// -- the workflow's own root node, the "main" steps-template node, StepGroup
// nodes for each `[[...]]` level -- is silently skipped, since none of them
// have a templateName matching "step-<N>".
//
// It also returns failureDetail: a human-readable "<step>: <message>" for
// the first node found in a Failed/Error phase, used by Status as a
// fallback when the workflow-level status.message is empty.
func extractStepUpdates(nodes map[string]interface{}) ([]WorkflowStepUpdate, string) {
	type indexedNode struct {
		index int
		node  map[string]interface{}
	}
	var found []indexedNode
	for _, raw := range nodes {
		node, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		templateName, _, _ := unstructured.NestedString(node, "templateName")
		index, ok := parseStepIndex(templateName)
		if !ok {
			continue
		}
		found = append(found, indexedNode{index: index, node: node})
	}
	// status.nodes is a map (unordered by definition) keyed by opaque node
	// IDs -- sorting by step index before building the return slice keeps
	// WorkflowReport.Steps in a deterministic, topology-order sequence
	// rather than however Go happened to range over the map this call.
	sort.Slice(found, func(i, j int) bool { return found[i].index < found[j].index })

	updates := make([]WorkflowStepUpdate, 0, len(found))
	var failureDetail string
	for _, f := range found {
		argoPhase, _, _ := unstructured.NestedString(f.node, "phase")
		result, _, _ := unstructured.NestedString(f.node, "outputs", "result")
		phase := mapNodePhase(argoPhase)
		updates = append(updates, WorkflowStepUpdate{Index: f.index, Phase: phase, Output: result})

		if failureDetail == "" && phase == topologyv1alpha1.RunPhaseFailed {
			nodeMessage, _, _ := unstructured.NestedString(f.node, "message")
			failureDetail = fmt.Sprintf("%s: %s", stepTemplateName(f.index), nodeMessage)
		}
	}
	return updates, failureDetail
}

// parseStepIndex parses "step-<N>" (see stepTemplateName in compiler.go)
// back into N, reporting ok=false for anything else -- including the
// "main" template/StepGroup nodes and any node with no templateName at
// all (e.g. the workflow's own root node).
func parseStepIndex(templateName string) (int, bool) {
	suffix, ok := strings.CutPrefix(templateName, "step-")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(suffix)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}
