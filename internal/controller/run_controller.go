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
	"errors"
	"fmt"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	topologyv1alpha1 "github.com/devopsloop-ss/weaverloop/api/v1alpha1"
)

// RunReconciler reconciles a Run object
type RunReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// WorkflowRunner is this ticket's (#4) seam onto Argo Workflows -- see
	// its doc comment in workflow_runner.go for why it's an interface
	// rather than RunReconciler talking to ArgoWorkflowRunner directly.
	// cmd/main.go wires in the real ArgoWorkflowRunner; tests
	// (run_controller_test.go) wire in a fake. Must be set before
	// Reconcile is ever called on a Run that reaches RunPhaseReady -- a nil
	// WorkflowRunner would panic there, which is intentional: it means
	// something failed to wire the controller up correctly, not a
	// condition worth handling gracefully at runtime.
	WorkflowRunner WorkflowRunner
}

// Condition types set on Run.status.conditions.
//
// conditionTypeReady is a coarse, top-level summary a caller can poll
// without knowing this controller's internals -- the informal Kubernetes
// convention (similar to Pod's "Ready" condition). conditionTypeResolved is
// the narrower, specific signal ticket #3's boundary asked for: whether
// spec.topologyRef resolves to a valid Topology. Splitting them left room
// for this ticket (#4) to add its own, more specific condition --
// conditionTypeWorkflowSubmitted, below -- without overloading what "Ready"
// means.
const (
	conditionTypeReady            = "Ready"
	conditionTypeTopologyResolved = "TopologyResolved"

	// conditionTypeWorkflowSubmitted is this ticket's (#4) own condition
	// type, split out from conditionTypeReady the same way
	// conditionTypeTopologyResolved was split out from it originally
	// (ticket #3): "did this Run's Topology resolve" and "did this Run's
	// compiled Workflow get submitted/how is it doing" are separate
	// questions, each worth polling independently of the coarse top-level
	// Ready summary.
	conditionTypeWorkflowSubmitted = "WorkflowSubmitted"
)

// Condition/log reasons. Kept as named constants -- rather than string
// literals scattered through Reconcile and validateTopologyRef -- so the
// small vocabulary of "why" a Run is in a given state is defined once.
const (
	reasonPending          = "Pending"
	reasonValidating       = "Validating"
	reasonTopologyResolved = "TopologyResolved"
	reasonTopologyNotFound = "TopologyNotFound"
	reasonTopologyInvalid  = "TopologyInvalid"
	reasonReady            = "TopologyValidated"

	// Reasons introduced by this ticket (#4) -- see submitWorkflow and
	// syncWorkflow below for where each is actually set.
	reasonShapeUnsupported  = "ShapeUnsupported"
	reasonWorkflowSubmitted = "WorkflowSubmitted"
	reasonWorkflowRunning   = "WorkflowRunning"
	reasonWorkflowSucceeded = "WorkflowSucceeded"
	reasonWorkflowFailed    = "WorkflowFailed"
	reasonWorkflowMissing   = "WorkflowMissing"
)

// runTopologyRefIndexKey is the field-index key this controller registers
// (see SetupWithManager) on Run's spec.topologyRef.name. Indexing it is
// what lets topologyToRunRequests, below, answer "which Runs reference this
// Topology?" with a filtered List call against the manager's local cache,
// instead of listing every Run in the namespace and filtering client-side
// on every single Topology add/update/delete event. This is the standard
// controller-runtime pattern for watching a resource that's *referenced*
// rather than owned (owned resources get this for free via .Owns(), which
// relies on owner references instead of an arbitrary field) -- see
// https://book.kubebuilder.io/reference/watching-resources/externally-managed.html
const runTopologyRefIndexKey = ".spec.topologyRef.name"

// +kubebuilder:rbac:groups=topology.weaverloop.dev,resources=runs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=topology.weaverloop.dev,resources=runs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=topology.weaverloop.dev,resources=runs/finalizers,verbs=update
// +kubebuilder:rbac:groups=topology.weaverloop.dev,resources=topologies,verbs=get;list;watch
// This ticket (#4) is what actually needs to create/read/watch Argo
// Workflow objects -- see WorkflowRunner/ArgoWorkflowRunner. The verbs
// deliberately exclude "delete": this controller never deletes a Workflow
// it submitted -- see argo_types.go's TTLStrategy field for how completed
// Workflows get cleaned up instead (Argo's own garbage collection, not
// this controller reaching back in).
// +kubebuilder:rbac:groups=argoproj.io,resources=workflows,verbs=get;list;watch;create

// Reconcile drives a Run through the state machine defined by the RunPhase
// constants in api/v1alpha1/run_types.go. Ticket #3 built the left half;
// this ticket (#4) adds the right half:
//
//	"" (unset) --> Pending --> Validating --> Ready --> Running --> Succeeded
//	                                            |          |
//	                                            v          v
//	                                          Failed <-----+
//
// Each arrow above is its own Reconcile call: rather than computing the
// final verdict in one pass and jumping straight to it, every transition is
// persisted to status.phase before returning. That's what makes each hop
// visible via `kubectl get run -w` (or repeated `-o yaml`), instead of the
// object appearing to jump straight from blank to its final state. It also
// means there is no RequeueAfter/polling anywhere in this function: writing
// a status change is itself an Update to the very object this controller
// watches (see SetupWithManager's `For(&Run{})`), which generates a new
// watch event that the manager's work queue picks straight back up as the
// next Reconcile call. The other triggers are the Topology watch (for the
// pre-submission self-healing case described below) and, new in this
// ticket, a watch on the Argo Workflow this Run submits -- both registered
// in SetupWithManager.
//
// Validating/Ready/Failed(pre-submission) still re-validate topologyRef on
// every call the same way ticket #3 left them -- see applyTopologyValidation
// -- and Ready additionally attempts to submit a Workflow once validation
// still holds (see submitWorkflow). Running re-reads the submitted
// Workflow's status on every call (see syncWorkflow) and never re-validates
// topologyRef -- once a Workflow is actually executing against a live
// Ollama model, editing the Topology can't retroactively change what that
// run does. Succeeded is fully terminal. Failed is only self-healing in the
// pre-submission case (status.workflowName == ""); a Run whose *submitted*
// Workflow failed stays Failed -- see the Failed case below for why.
//
// If a verdict hasn't changed, no status write happens (see the DeepEqual
// check below) and nothing further is requeued -- the Run simply goes quiet
// until something relevant changes.
//
// req.NamespacedName identifies *which* Run changed, not *what* changed
// about it (see the identical note in topology_controller.go) -- so this
// always starts with a fresh r.Get rather than trusting any previously
// cached copy of the object.
func (r *RunReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var run topologyv1alpha1.Run
	if err := r.Get(ctx, req.NamespacedName, &run); err != nil {
		// NotFound here just means the Run was deleted since this event was
		// queued -- expected, not an error worth retrying.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// desired starts as a full copy of the Run's current status and is
	// mutated in place by whichever branch below fires. Building the "next"
	// status this way -- rather than calling r.Status().Update() from
	// inside each branch -- gives this function a single write path at the
	// bottom, and a single place to decide whether a write is even
	// necessary. That decision (the DeepEqual check further down) is what
	// keeps an already-stable Run quiet instead of rewriting identical
	// status on every reconcile forever.
	desired := run.Status.DeepCopy()

	switch run.Status.Phase {
	case "":
		// First time this controller has seen this Run. Recorded as its
		// own explicit phase (see the Reconcile doc comment above) rather
		// than silently treating "" as already-Pending.
		log.Info("Run picked up by controller", "name", run.Name, "namespace", run.Namespace)
		desired.Phase = topologyv1alpha1.RunPhasePending
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type:    conditionTypeReady,
			Status:  metav1.ConditionFalse,
			Reason:  reasonPending,
			Message: "Run has been queued for validation",
		})

	case topologyv1alpha1.RunPhasePending:
		log.Info("Starting topology validation", "name", run.Name, "namespace", run.Namespace, "topologyRef", run.Spec.TopologyRef.Name)
		desired.Phase = topologyv1alpha1.RunPhaseValidating
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type:    conditionTypeReady,
			Status:  metav1.ConditionFalse,
			Reason:  reasonValidating,
			Message: fmt.Sprintf("Resolving and validating topologyRef %q", run.Spec.TopologyRef.Name),
		})
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type:    conditionTypeTopologyResolved,
			Status:  metav1.ConditionUnknown,
			Reason:  reasonValidating,
			Message: "Resolution in progress",
		})

	case topologyv1alpha1.RunPhaseValidating:
		if _, err := r.applyTopologyValidation(ctx, &run, desired); err != nil {
			log.Error(err, "Failed to validate topologyRef", "name", run.Name, "namespace", run.Namespace)
			return ctrl.Result{}, err
		}

	case topologyv1alpha1.RunPhaseReady:
		// Re-validate first -- a Topology can in principle be edited into
		// something invalid between reaching Ready and this call (the same
		// self-heal-in-reverse case ticket #3 already handled for
		// Validating/Failed). Only once that re-check still says "valid" is
		// it safe to actually compile+submit a Workflow against it.
		topology, err := r.applyTopologyValidation(ctx, &run, desired)
		if err != nil {
			log.Error(err, "Failed to validate topologyRef", "name", run.Name, "namespace", run.Namespace)
			return ctrl.Result{}, err
		}
		if desired.Phase == topologyv1alpha1.RunPhaseReady {
			if err := r.submitWorkflow(ctx, &run, topology, desired); err != nil {
				// Transient (e.g. Create against the API server failed) --
				// distinct from the deterministic ErrUnsupportedShape case,
				// which submitWorkflow already turns into a Failed phase
				// (nil error) rather than returning it here. See
				// submitWorkflow's doc comment.
				log.Error(err, "Failed to submit Argo Workflow", "name", run.Name, "namespace", run.Namespace)
				return ctrl.Result{}, err
			}
		}

	case topologyv1alpha1.RunPhaseFailed:
		if run.Status.WorkflowName == "" {
			// Failed before ever submitting a Workflow (a topology
			// validation failure, or an unsupported shape) -- same
			// self-heal behavior ticket #3 established: re-validate, and
			// recover to Ready (which will then attempt submission on the
			// *next* call, per the Ready case above) if the Topology was
			// fixed.
			//
			// But: "resolves and is well-formed" is not the same as "will
			// compile". A Run that Failed because its Topology's shape has
			// no compiler (ErrUnsupportedShape at submission time) would
			// pass re-validation here, flip back to Ready, fail submission
			// again on the next call, land back in this branch... forever
			// -- an infinite Failed->Ready->Failed churn loop with a
			// status write on every hop (observed live before this check
			// existed, not hypothetical). So validation runs against a
			// *scratch* copy first, and its Ready verdict is only adopted
			// if the shape would also compile; otherwise desired keeps the
			// same Failed/ShapeUnsupported verdict submitWorkflow set
			// (re-asserted idempotently -- SetStatusCondition leaves
			// lastTransitionTime alone when the status doesn't change), so
			// the no-write DeepEqual short-circuit puts the Run to sleep
			// until a Topology edit (e.g. shape changed to Sequential)
			// triggers the watch and re-runs this check. The scratch copy
			// matters: letting applyTopologyValidation flip Ready to True
			// on desired and then flipping it back would churn that
			// condition's lastTransitionTime on every pass, defeating the
			// short-circuit just as badly as the phase flip did.
			scratch := desired.DeepCopy()
			topology, err := r.applyTopologyValidation(ctx, &run, scratch)
			if err != nil {
				log.Error(err, "Failed to validate topologyRef", "name", run.Name, "namespace", run.Namespace)
				return ctrl.Result{}, err
			}
			if topology != nil {
				if shapeErr := checkShapeSupported(topology); shapeErr != nil {
					// Keep the TopologyResolved condition scratch computed
					// (the reference genuinely resolves -- that part of the
					// self-heal verdict is still accurate and idempotent),
					// but override the overall outcome back to the
					// deterministic ShapeUnsupported failure.
					if resolved := meta.FindStatusCondition(scratch.Conditions, conditionTypeTopologyResolved); resolved != nil {
						meta.SetStatusCondition(&desired.Conditions, *resolved)
					}
					applyShapeUnsupported(desired, shapeErr)
				} else {
					*desired = *scratch
				}
			} else {
				// Still invalid/missing -- adopt scratch's (Failed) verdict
				// wholesale, exactly as before this shape check existed.
				*desired = *scratch
			}
		} else {
			// Failed *after* a Workflow was actually submitted and run
			// against a live model -- a historical fact about this specific
			// Run's specific execution attempt. Editing the Topology now
			// doesn't retroactively change what already happened, and
			// there's no re-submission story in this ticket's scope (a new
			// Run is how you retry) -- so this is intentionally a true
			// terminal state, not self-healing.
			return ctrl.Result{}, nil
		}

	case topologyv1alpha1.RunPhaseRunning:
		if err := r.syncWorkflow(ctx, &run, desired); err != nil {
			log.Error(err, "Failed to sync Argo Workflow status", "name", run.Name, "namespace", run.Namespace, "workflowName", run.Status.WorkflowName)
			return ctrl.Result{}, err
		}

	case topologyv1alpha1.RunPhaseSucceeded:
		// Fully terminal -- a succeeded Workflow's outcome doesn't change
		// after the fact, so there's nothing further for this controller to
		// do (see the Reconcile doc comment above).
		return ctrl.Result{}, nil

	default:
		// A phase this controller doesn't recognize at all (shouldn't be
		// reachable given the CRD's own Enum validation on status.phase in
		// run_types.go, but handled defensively rather than assumed away).
		log.Info("Run in unrecognized phase; leaving it alone", "name", run.Name, "namespace", run.Namespace, "phase", run.Status.Phase)
		return ctrl.Result{}, nil
	}

	desired.ObservedGeneration = run.Generation

	if apiequality.Semantic.DeepEqual(&run.Status, desired) {
		// Nothing actually changed -- the "re-validated an already-stable
		// Run and got the same answer" case described in the doc comment
		// above. Skip the write entirely: even a byte-for-byte-identical
		// Update still bumps resourceVersion and generates a watch event,
		// which would otherwise turn this into an infinite reconcile loop
		// disguised as a "watch-driven" controller.
		return ctrl.Result{}, nil
	}

	run.Status = *desired
	if err := r.Status().Update(ctx, &run); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// validateTopologyRef resolves run.Spec.TopologyRef against the API server
// and checks that the resolved Topology is well-formed enough to
// (eventually) compile. It returns exactly one of three outcomes:
//
//   - (topology, "", "", nil)     -- resolved and valid.
//   - (nil, reason, message, nil) -- resolved-but-invalid, or not found at
//     all. This is a verdict *about the Run*, not a Go error -- callers
//     should record it in status, not retry.
//   - (nil, "", "", err)          -- a genuine error (e.g. the API server
//     briefly unreachable). Callers should return it from Reconcile so
//     controller-runtime retries with backoff.
func (r *RunReconciler) validateTopologyRef(ctx context.Context, run *topologyv1alpha1.Run) (*topologyv1alpha1.Topology, string, string, error) {
	var topology topologyv1alpha1.Topology
	// TopologyReference is deliberately same-namespace-only for now (see
	// its doc comment in run_types.go), so the Run's own namespace is used
	// here rather than anything from the reference itself.
	key := types.NamespacedName{Namespace: run.Namespace, Name: run.Spec.TopologyRef.Name}
	if err := r.Get(ctx, key, &topology); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, reasonTopologyNotFound, fmt.Sprintf("Topology %q not found in namespace %q", run.Spec.TopologyRef.Name, run.Namespace), nil
		}
		return nil, "", "", err
	}

	// The CRD schema already rules out an empty topology (MinItems=1 on
	// spec.steps) or an unnamed step (MinLength=1 on each step's name) at
	// admission time -- see topology_types.go. What OpenAPI validation
	// can't express is "unique among siblings in a list", which is exactly
	// the gap TopologyStep.Name's doc comment assigns to this controller. A
	// Sequential topology with a repeated step name would make "step N's
	// output feeds step N+1" (ticket #4) ambiguous about which step a
	// result belongs to, so it's caught here rather than left for the
	// compiler to trip over later.
	seen := make(map[string]struct{}, len(topology.Spec.Steps))
	for _, step := range topology.Spec.Steps {
		if _, dup := seen[step.Name]; dup {
			return nil, reasonTopologyInvalid, fmt.Sprintf("Topology %q has a duplicate step name %q", topology.Name, step.Name), nil
		}
		seen[step.Name] = struct{}{}
	}

	return &topology, "", "", nil
}

// applyTopologyValidation resolves+validates run.Spec.TopologyRef (via
// validateTopologyRef) and writes the outcome onto desired: RunPhaseFailed
// with a TopologyResolved/Ready=False pair of conditions if invalid,
// RunPhaseReady with them both True if valid. This is exactly ticket #3's
// original Validating/Ready/Failed branch, factored out into its own
// function so this ticket (#4) can call it from three separate Reconcile
// cases (Validating, Ready, and Failed-before-submission) without
// duplicating the condition-setting logic three times -- see the Reconcile
// doc comment for why those are now three separate cases instead of one
// merged one.
//
// Returns the resolved Topology when validation succeeded (nil otherwise)
// so a caller about to attempt Argo submission (the Ready case) doesn't
// need a second Get for the same object. A non-nil error means a genuine,
// likely-transient problem (e.g. the API server briefly unreachable) --
// desired is left untouched in that case, and callers should return the
// error from Reconcile so controller-runtime retries with backoff.
func (r *RunReconciler) applyTopologyValidation(ctx context.Context, run *topologyv1alpha1.Run, desired *topologyv1alpha1.RunStatus) (*topologyv1alpha1.Topology, error) {
	log := logf.FromContext(ctx)

	topology, invalidReason, invalidMessage, err := r.validateTopologyRef(ctx, run)
	if err != nil {
		return nil, err
	}

	if invalidReason != "" {
		log.Info("Topology validation failed", "name", run.Name, "namespace", run.Namespace, "reason", invalidReason, "message", invalidMessage)
		desired.Phase = topologyv1alpha1.RunPhaseFailed
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type:    conditionTypeTopologyResolved,
			Status:  metav1.ConditionFalse,
			Reason:  invalidReason,
			Message: invalidMessage,
		})
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type:    conditionTypeReady,
			Status:  metav1.ConditionFalse,
			Reason:  invalidReason,
			Message: invalidMessage,
		})
		return nil, nil
	}

	log.Info("Topology validated", "name", run.Name, "namespace", run.Namespace, "topology", topology.Name)
	desired.Phase = topologyv1alpha1.RunPhaseReady
	meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
		Type:    conditionTypeTopologyResolved,
		Status:  metav1.ConditionTrue,
		Reason:  reasonTopologyResolved,
		Message: fmt.Sprintf("Topology %q resolved (%s, %d step(s))", topology.Name, topology.Spec.Shape, len(topology.Spec.Steps)),
	})
	meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
		Type:    conditionTypeReady,
		Status:  metav1.ConditionTrue,
		Reason:  reasonReady,
		Message: "Topology resolved and validated; submitting to Argo",
	})
	return topology, nil
}

// submitWorkflow compiles topology+run into an Argo Workflow (via
// r.WorkflowRunner.Submit) and, on success, advances desired from Ready to
// Running: recording status.workflowName, status.startTime, and an initial
// status.steps list (one StepResult per topology.spec.steps entry, in the
// same order, all starting at RunPhasePending) for syncWorkflow to update
// in place on later calls -- see WorkflowReport.Steps' doc comment in
// workflow_runner.go for why that shared index-based ordering matters.
//
// Two outcomes are *not* a Go error, and instead directly set
// desired.Phase = RunPhaseFailed: topology being nil (the caller's own
// re-validation, immediately before this call, already found it invalid --
// nothing to submit) and r.WorkflowRunner.Submit failing with
// ErrUnsupportedShape (a deterministic "this Topology's shape will never
// compile" verdict, not a transient problem). Any other Submit error is
// returned as-is, for the caller to return from Reconcile and let
// controller-runtime retry with backoff.
func (r *RunReconciler) submitWorkflow(ctx context.Context, run *topologyv1alpha1.Run, topology *topologyv1alpha1.Topology, desired *topologyv1alpha1.RunStatus) error {
	log := logf.FromContext(ctx)

	if topology == nil {
		// applyTopologyValidation already set desired.Phase = Failed with
		// the relevant conditions in this case -- nothing more to do.
		return nil
	}

	workflowName, err := r.WorkflowRunner.Submit(ctx, run, topology)
	if err != nil {
		if errors.Is(err, ErrUnsupportedShape) {
			log.Info("Topology shape not supported by the sequential compiler", "name", run.Name, "namespace", run.Namespace, "topology", topology.Name, "shape", topology.Spec.Shape)
			applyShapeUnsupported(desired, err)
			return nil
		}
		return fmt.Errorf("submitting Argo Workflow: %w", err)
	}

	log.Info("Submitted Argo Workflow", "name", run.Name, "namespace", run.Namespace, "workflowName", workflowName)
	desired.Phase = topologyv1alpha1.RunPhaseRunning
	desired.WorkflowName = workflowName
	now := metav1.Now()
	desired.StartTime = &now
	desired.Steps = make([]topologyv1alpha1.StepResult, len(topology.Spec.Steps))
	for i, step := range topology.Spec.Steps {
		desired.Steps[i] = topologyv1alpha1.StepResult{Name: step.Name, Phase: topologyv1alpha1.RunPhasePending}
	}
	meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
		Type:    conditionTypeWorkflowSubmitted,
		Status:  metav1.ConditionTrue,
		Reason:  reasonWorkflowSubmitted,
		Message: fmt.Sprintf("Argo Workflow %q submitted", workflowName),
	})
	meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
		Type:    conditionTypeReady,
		Status:  metav1.ConditionFalse,
		Reason:  reasonWorkflowRunning,
		Message: fmt.Sprintf("Argo Workflow %q running", workflowName),
	})
	return nil
}

// applyShapeUnsupported records the deterministic "this Topology's shape
// will never compile" verdict (err wraps ErrUnsupportedShape) onto desired:
// Failed, with matching WorkflowSubmitted/Ready conditions. Shared by
// submitWorkflow (where the verdict is first discovered, on the Ready ->
// submit path) and the Failed case in Reconcile (which must re-assert the
// exact same verdict on re-validation to avoid the Ready<->Failed churn
// loop described there) -- keeping both writers byte-identical is what
// makes the DeepEqual no-write short-circuit actually fire in the latter.
func applyShapeUnsupported(desired *topologyv1alpha1.RunStatus, err error) {
	desired.Phase = topologyv1alpha1.RunPhaseFailed
	meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
		Type:    conditionTypeWorkflowSubmitted,
		Status:  metav1.ConditionFalse,
		Reason:  reasonShapeUnsupported,
		Message: err.Error(),
	})
	meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
		Type:    conditionTypeReady,
		Status:  metav1.ConditionFalse,
		Reason:  reasonShapeUnsupported,
		Message: err.Error(),
	})
}

// syncWorkflow reads the current state of this Run's already-submitted
// Workflow (via r.WorkflowRunner.Status) and reflects it onto desired:
// per-step StepResult phase/output updates (see WorkflowReport.Steps), plus
// the overall phase transition to Running (unchanged)/Succeeded/Failed. A
// Workflow that's disappeared out-of-band (found == false) is treated as a
// definite Failed verdict, not a transient error -- see WorkflowRunner.
// Status' doc comment.
func (r *RunReconciler) syncWorkflow(ctx context.Context, run *topologyv1alpha1.Run, desired *topologyv1alpha1.RunStatus) error {
	log := logf.FromContext(ctx)

	report, found, err := r.WorkflowRunner.Status(ctx, run.Status.WorkflowName)
	if err != nil {
		return fmt.Errorf("reading Argo Workflow %q status: %w", run.Status.WorkflowName, err)
	}
	if !found {
		log.Info("Argo Workflow no longer exists", "name", run.Name, "namespace", run.Namespace, "workflowName", run.Status.WorkflowName)
		desired.Phase = topologyv1alpha1.RunPhaseFailed
		now := metav1.Now()
		desired.CompletionTime = &now
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type:    conditionTypeWorkflowSubmitted,
			Status:  metav1.ConditionFalse,
			Reason:  reasonWorkflowMissing,
			Message: fmt.Sprintf("Argo Workflow %q no longer exists", run.Status.WorkflowName),
		})
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type:    conditionTypeReady,
			Status:  metav1.ConditionFalse,
			Reason:  reasonWorkflowMissing,
			Message: fmt.Sprintf("Argo Workflow %q no longer exists", run.Status.WorkflowName),
		})
		return nil
	}

	for _, update := range report.Steps {
		if update.Index < 0 || update.Index >= len(desired.Steps) {
			// Defensive only -- desired.Steps was sized to
			// len(topology.spec.steps) at submission time (submitWorkflow)
			// and the compiler never emits a step-<N> template outside that
			// range, so this shouldn't be reachable in practice.
			log.Info("Ignoring workflow step update with out-of-range index", "name", run.Name, "namespace", run.Namespace, "index", update.Index, "stepCount", len(desired.Steps))
			continue
		}
		desired.Steps[update.Index].Phase = update.Phase
		desired.Steps[update.Index].Output = update.Output
	}

	switch report.Phase {
	case topologyv1alpha1.RunPhaseSucceeded:
		log.Info("Argo Workflow succeeded", "name", run.Name, "namespace", run.Namespace, "workflowName", run.Status.WorkflowName)
		desired.Phase = topologyv1alpha1.RunPhaseSucceeded
		now := metav1.Now()
		desired.CompletionTime = &now
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type:    conditionTypeWorkflowSubmitted,
			Status:  metav1.ConditionTrue,
			Reason:  reasonWorkflowSucceeded,
			Message: "Argo Workflow succeeded",
		})
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type:    conditionTypeReady,
			Status:  metav1.ConditionTrue,
			Reason:  reasonWorkflowSucceeded,
			Message: "Run completed successfully",
		})
	case topologyv1alpha1.RunPhaseFailed:
		log.Info("Argo Workflow failed", "name", run.Name, "namespace", run.Namespace, "workflowName", run.Status.WorkflowName, "message", report.Message)
		desired.Phase = topologyv1alpha1.RunPhaseFailed
		now := metav1.Now()
		desired.CompletionTime = &now
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type:    conditionTypeWorkflowSubmitted,
			Status:  metav1.ConditionFalse,
			Reason:  reasonWorkflowFailed,
			Message: report.Message,
		})
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type:    conditionTypeReady,
			Status:  metav1.ConditionFalse,
			Reason:  reasonWorkflowFailed,
			Message: report.Message,
		})
	default:
		// Still running -- update the Ready condition's message so a
		// `kubectl describe run` while it's in flight shows current
		// progress, but leave desired.Phase at RunPhaseRunning (already set
		// when this Run was submitted) and don't touch CompletionTime.
		meta.SetStatusCondition(&desired.Conditions, metav1.Condition{
			Type:    conditionTypeReady,
			Status:  metav1.ConditionFalse,
			Reason:  reasonWorkflowRunning,
			Message: fmt.Sprintf("Argo Workflow %q running", run.Status.WorkflowName),
		})
	}
	return nil
}

// workflowRunLabel and workflowRunNamespaceLabel are the labels
// compileWorkflow (compiler.go) stamps onto every Workflow it builds,
// recording which Run submitted it. workflowToRunRequests (below) reads
// them back to map a Workflow watch event to a reconcile.Request -- an
// ownerReference can't be used for this the way topologyToRunRequests uses
// an index instead of one, but for a different reason: Kubernetes owner
// references only work within a single namespace (or from a namespaced
// object up to a cluster-scoped one), and a Run's Workflow deliberately
// lives in a different namespace (the fixed Argo namespace, see
// CompileOptions.Namespace) than the Run itself can.
const (
	workflowRunLabel          = "weaverloop.dev/run"
	workflowRunNamespaceLabel = "weaverloop.dev/run-namespace"
)

// workflowToRunRequests maps a single Workflow watch event (add/update/
// delete) to a reconcile request for the Run that submitted it, read off
// the labels described above. Returns no requests for a Workflow missing
// either label -- e.g. one created by something other than this
// controller, which shouldn't cause a spurious Run reconcile.
func workflowToRunRequests(_ context.Context, obj client.Object) []reconcile.Request {
	labels := obj.GetLabels()
	runName := labels[workflowRunLabel]
	runNamespace := labels[workflowRunNamespaceLabel]
	if runName == "" || runNamespace == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: runName, Namespace: runNamespace}}}
}

// SetupWithManager sets up the controller with the Manager.
func (r *RunReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// Register the field index described at runTopologyRefIndexKey's
	// declaration, so topologyToRunRequests can look up "which Runs
	// reference this Topology" via an indexed List instead of scanning
	// every Run in the namespace on every Topology event.
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &topologyv1alpha1.Run{}, runTopologyRefIndexKey, func(obj client.Object) []string {
		run, ok := obj.(*topologyv1alpha1.Run)
		if !ok || run.Spec.TopologyRef.Name == "" {
			return nil
		}
		return []string{run.Spec.TopologyRef.Name}
	}); err != nil {
		return err
	}

	return ctrl.NewControllerManagedBy(mgr).
		For(&topologyv1alpha1.Run{}).
		// Watches (as opposed to Owns, which relies on owner references) is
		// for objects this controller reacts to without owning: a Run
		// references a Topology by name but doesn't own it -- a Topology
		// can outlive, or be shared across, many Runs. Every Topology add/
		// update/delete event is mapped, via topologyToRunRequests, to
		// reconcile requests for whichever Runs' spec.topologyRef points at
		// it. This is what lets an initially-missing or later-broken
		// Topology being created/fixed self-heal a Failed Run with zero
		// polling -- see the Reconcile doc comment's note on Ready/Failed
		// not being fully terminal.
		Watches(
			&topologyv1alpha1.Topology{},
			handler.EnqueueRequestsFromMapFunc(r.topologyToRunRequests),
		).
		// A second Watches, this time on the Argo Workflow objects this
		// ticket's controller itself submits (see submitWorkflow) --
		// workflow-controller (Argo's own operator, installed by its Helm
		// chart) writes status updates onto these objects as pods
		// start/finish, and watching them is what lets syncWorkflow react
		// to that progress the instant it happens, the same watch-driven
		// (no polling) style as everything else in this controller. Built
		// against an *unstructured.Unstructured with workflowGVK set,
		// rather than a typed Workflow object, because this repo
		// deliberately doesn't import Argo's Go types or register them in
		// any Scheme -- see workflowGVK's doc comment in argo_types.go for
		// why that's fine: controller-runtime's cache can watch any GVK the
		// API server's discovery info knows about, typed or not.
		Watches(
			newWorkflowWatchObject(),
			handler.EnqueueRequestsFromMapFunc(workflowToRunRequests),
		).
		Named("run").
		Complete(r)
}

// newWorkflowWatchObject builds the empty, GVK-tagged
// *unstructured.Unstructured that SetupWithManager's second Watches call
// uses to identify *which* CustomResource to watch -- Watches only inspects
// the object's GroupVersionKind (via obj.GetObjectKind()), never anything
// else about it, so an otherwise-empty object is all a watch registration
// needs. A small function (rather than a package-level var) so each call
// gets its own instance -- controller-runtime mutates the object it's
// handed internally, and sharing one across calls (there's currently only
// one, but this avoids the sharp edge entirely) would be an easy latent bug
// to introduce later.
func newWorkflowWatchObject() *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(workflowGVK)
	return u
}

// topologyToRunRequests maps a single Topology watch event to reconcile
// requests for every Run, in the same namespace, whose spec.topologyRef.name
// points at it -- using the field index registered in SetupWithManager.
// controller-runtime calls this once per watched Topology add/update/delete
// event, handing it the (post-event) Topology object.
func (r *RunReconciler) topologyToRunRequests(ctx context.Context, obj client.Object) []reconcile.Request {
	topology, ok := obj.(*topologyv1alpha1.Topology)
	if !ok {
		return nil
	}

	var runs topologyv1alpha1.RunList
	if err := r.List(ctx, &runs,
		client.InNamespace(topology.Namespace),
		client.MatchingFields{runTopologyRefIndexKey: topology.Name},
	); err != nil {
		logf.FromContext(ctx).Error(err, "Failed to list Runs referencing Topology", "topology", topology.Name, "namespace", topology.Namespace)
		return nil
	}

	requests := make([]reconcile.Request, 0, len(runs.Items))
	for _, run := range runs.Items {
		requests = append(requests, reconcile.Request{
			NamespacedName: types.NamespacedName{Name: run.Name, Namespace: run.Namespace},
		})
	}
	return requests
}
