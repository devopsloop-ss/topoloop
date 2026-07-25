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

	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	topologyv1alpha1 "github.com/devopsloop-ss/weaverloop/api/v1alpha1"
)

// TopologyReconciler reconciles a Topology object
type TopologyReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=topology.weaverloop.dev,resources=topologies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=topology.weaverloop.dev,resources=topologies/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=topology.weaverloop.dev,resources=topologies/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
//
// This is a deliberate stub for ticket #2 (CRD design + codegen + controller
// scaffold): a Topology has no independent behavior of its own to reconcile
// yet -- it's a passive definition that a Run (see run_controller.go)
// references. All this does today is prove the wiring works end to end
// (manager -> informer/watch -> this function gets called) by logging that
// it saw an event. Real logic -- e.g. validating step names are unique
// within a Topology, or setting an Available/Progressing condition on
// TopologyStatus -- is out of scope here; see ticket #3.
//
// req.NamespacedName identifies *which* Topology changed, not *what*
// changed about it -- controller-runtime's watch mechanism intentionally
// only tells you "go look at this object again", never a diff. That's why
// every real Reconcile starts with r.Get(ctx, req.NamespacedName, &obj) to
// fetch current state, rather than being handed the object directly.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.24.1/pkg/reconcile
func (r *TopologyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	// Fetching the object (rather than only logging req.NamespacedName)
	// means this stub also exercises the controller's read path against
	// the API server/cache, not just the watch trigger -- closer to what a
	// real reconciler will do first in ticket #3.
	var topology topologyv1alpha1.Topology
	if err := r.Get(ctx, req.NamespacedName, &topology); err != nil {
		// A NotFound error here just means the Topology was deleted after
		// the event that triggered this Reconcile was queued -- not a real
		// error. client.IgnoreNotFound turns that specific case into a nil
		// error so we don't requeue/log a failure for it, while any other
		// error (e.g. the API server being briefly unreachable) still
		// propagates so controller-runtime retries with backoff.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	log.Info("saw Topology event", "name", topology.Name, "namespace", topology.Namespace, "shape", topology.Spec.Shape, "steps", len(topology.Spec.Steps))

	// ctrl.Result{} with a nil error means "reconciliation succeeded, don't
	// requeue" -- controller-runtime will call Reconcile again only on the
	// next actual change to this object (or a related watched object).
	return ctrl.Result{}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *TopologyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&topologyv1alpha1.Topology{}).
		Named("topology").
		Complete(r)
}
