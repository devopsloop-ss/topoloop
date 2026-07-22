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

	topologyv1alpha1 "github.com/devopsloop-ss/topoloop/api/v1alpha1"
)

// RunReconciler reconciles a Run object
type RunReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=topology.topoloop.dev,resources=runs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=topology.topoloop.dev,resources=runs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=topology.topoloop.dev,resources=runs/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
//
// This is a deliberate stub for ticket #2 (CRD design + codegen + controller
// scaffold). The *real* Run reconciler -- ticket #3 -- is where the actual
// product logic lives: resolving spec.topologyRef to a Topology, compiling
// it to an Argo Workflow (ticket #4), submitting that Workflow, and
// reflecting its progress back into RunStatus (phase, per-step results,
// timestamps). None of that belongs in this ticket; this just proves a Run
// object triggers this controller at all.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.24.1/pkg/reconcile
func (r *RunReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var run topologyv1alpha1.Run
	if err := r.Get(ctx, req.NamespacedName, &run); err != nil {
		// See the identical comment in topology_controller.go's Reconcile:
		// NotFound here just means the Run was deleted since this event
		// was queued, which is expected and not an error worth retrying.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	log.Info("saw Run event", "name", run.Name, "namespace", run.Namespace, "topologyRef", run.Spec.TopologyRef.Name, "phase", run.Status.Phase)

	return ctrl.Result{}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *RunReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&topologyv1alpha1.Run{}).
		Named("run").
		Complete(r)
}
