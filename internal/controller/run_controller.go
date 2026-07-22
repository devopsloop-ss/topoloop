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

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	topologyv1alpha1 "github.com/devopsloop-ss/topoloop/api/v1alpha1"
)

// RunReconciler reconciles a Run object
type RunReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// Condition types set on Run.status.conditions.
//
// conditionTypeReady is a coarse, top-level summary a caller can poll
// without knowing this controller's internals -- the informal Kubernetes
// convention (similar to Pod's "Ready" condition). conditionTypeResolved is
// the narrower, specific signal this ticket's boundary asks for: whether
// spec.topologyRef resolves to a valid Topology. Splitting them means a
// later controller (ticket #4, once it starts submitting Argo Workflows)
// can add its own conditions -- e.g. "WorkflowSubmitted" -- without
// overloading what "Ready" means here.
const (
	conditionTypeReady            = "Ready"
	conditionTypeTopologyResolved = "TopologyResolved"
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

// +kubebuilder:rbac:groups=topology.topoloop.dev,resources=runs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=topology.topoloop.dev,resources=runs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=topology.topoloop.dev,resources=runs/finalizers,verbs=update
// +kubebuilder:rbac:groups=topology.topoloop.dev,resources=topologies,verbs=get;list;watch

// Reconcile drives a Run through the state machine defined by the RunPhase
// constants in api/v1alpha1/run_types.go:
//
//	"" (unset) --> Pending --> Validating --> Ready | Failed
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
// next Reconcile call. The only other trigger is the Topology watch, also
// registered in SetupWithManager, for the self-healing case described below.
//
// Ready and Failed are not fully terminal: every call to this function,
// including ones where the Run is already in one of those phases,
// re-validates using validateTopologyRef. If the verdict hasn't changed, no
// status write happens (see the DeepEqual check below) and nothing further
// is requeued -- the Run simply goes quiet until something relevant changes
// (its own spec/generation, or the referenced Topology). If the verdict
// *has* changed -- e.g. a previously-missing Topology now exists, or a
// previously-valid one was edited into an invalid one -- the new phase is
// written and observed the same way as any other transition.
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

	case topologyv1alpha1.RunPhaseValidating, topologyv1alpha1.RunPhaseReady, topologyv1alpha1.RunPhaseFailed:
		topology, invalidReason, invalidMessage, err := r.validateTopologyRef(ctx, &run)
		if err != nil {
			// A genuine (likely transient) error -- e.g. the API server
			// being briefly unreachable -- not a verdict about the Run at
			// all, so status is left untouched. Returning it lets
			// controller-runtime requeue with exponential backoff, which is
			// the one legitimate "retry" path in this function; everything
			// else relies purely on watch-driven re-triggering.
			log.Error(err, "Failed to validate topologyRef", "name", run.Name, "namespace", run.Namespace)
			return ctrl.Result{}, err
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
		} else {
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
				Message: "Topology resolved and validated; not yet submitted to Argo (see ticket #4)",
			})
		}

	default:
		// A phase this ticket doesn't know about -- e.g. RunPhaseRunning or
		// RunPhaseSucceeded, reserved in the RunPhase enum for ticket #4's
		// Argo submission logic. Nothing to do here; leave it alone rather
		// than guessing at what a future controller would want.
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
		Named("run").
		Complete(r)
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
