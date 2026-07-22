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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	topologyv1alpha1 "github.com/devopsloop-ss/topoloop/api/v1alpha1"
)

// reconcileUntilPhase repeatedly calls Reconcile for the same
// NamespacedName until the Run's status.phase settles on `want`, or fails
// the spec after a generous number of attempts. This mirrors how the real
// controller actually makes progress -- each Reconcile call performs at
// most one state transition (see run_controller.go's Reconcile doc comment)
// and relies on its own status write to trigger the next call via the
// watch -- but these tests invoke Reconcile directly rather than running a
// live manager, so nothing re-triggers it automatically; this helper drives
// the loop by hand instead. It also doubles as an assertion that the
// reconciler always terminates in a bounded number of steps rather than
// looping forever on a Run that never resolves.
func reconcileUntilPhase(ctx context.Context, r *RunReconciler, key types.NamespacedName, want topologyv1alpha1.RunPhase) *topologyv1alpha1.Run {
	GinkgoHelper()

	run := &topologyv1alpha1.Run{}
	for i := 0; i < 10; i++ {
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, key, run)).To(Succeed())
		if run.Status.Phase == want {
			return run
		}
	}
	Fail("Run " + key.String() + " never reached phase " + string(want) + "; last seen phase was " + string(run.Status.Phase))
	return nil
}

var _ = Describe("Run Controller", func() {
	ctx := context.Background()
	reconciler := &RunReconciler{}

	BeforeEach(func() {
		reconciler.Client = k8sClient
		reconciler.Scheme = k8sClient.Scheme()
	})

	Context("When the referenced Topology exists and is valid", func() {
		const (
			topologyName = "run-ctrl-happy-topology"
			runName      = "run-ctrl-happy-run"
			namespace    = "default"
		)
		runKey := types.NamespacedName{Name: runName, Namespace: namespace}

		BeforeEach(func() {
			topology := &topologyv1alpha1.Topology{
				ObjectMeta: metav1.ObjectMeta{Name: topologyName, Namespace: namespace},
				Spec: topologyv1alpha1.TopologySpec{
					Shape: topologyv1alpha1.TopologyShapeSequential,
					Steps: []topologyv1alpha1.TopologyStep{
						{Name: "summarize", Agent: topologyv1alpha1.AgentSpec{Instructions: "summarize"}},
						{Name: "critique", Agent: topologyv1alpha1.AgentSpec{Instructions: "critique"}},
					},
				},
			}
			Expect(k8sClient.Create(ctx, topology)).To(Succeed())

			run := &topologyv1alpha1.Run{
				ObjectMeta: metav1.ObjectMeta{Name: runName, Namespace: namespace},
				Spec: topologyv1alpha1.RunSpec{
					TopologyRef: topologyv1alpha1.TopologyReference{Name: topologyName},
				},
			}
			Expect(k8sClient.Create(ctx, run)).To(Succeed())
		})

		AfterEach(func() {
			Expect(k8sClient.Delete(ctx, &topologyv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: runName, Namespace: namespace}})).To(Succeed())
			Expect(k8sClient.Delete(ctx, &topologyv1alpha1.Topology{ObjectMeta: metav1.ObjectMeta{Name: topologyName, Namespace: namespace}})).To(Succeed())
		})

		It("walks Pending -> Validating -> Ready and sets Ready/TopologyResolved conditions True", func() {
			By("reaching Pending on the first reconcile")
			run := &topologyv1alpha1.Run{}
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: runKey})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, runKey, run)).To(Succeed())
			Expect(run.Status.Phase).To(Equal(topologyv1alpha1.RunPhasePending))

			By("eventually reaching Ready")
			run = reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseReady)

			readyCond := meta.FindStatusCondition(run.Status.Conditions, conditionTypeReady)
			Expect(readyCond).NotTo(BeNil())
			Expect(readyCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(readyCond.Reason).To(Equal(reasonReady))

			resolvedCond := meta.FindStatusCondition(run.Status.Conditions, conditionTypeTopologyResolved)
			Expect(resolvedCond).NotTo(BeNil())
			Expect(resolvedCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(resolvedCond.Reason).To(Equal(reasonTopologyResolved))

			Expect(run.Status.ObservedGeneration).To(Equal(run.Generation))
		})

		It("is idempotent once Ready: re-reconciling makes no further writes", func() {
			reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseReady)

			before := &topologyv1alpha1.Run{}
			Expect(k8sClient.Get(ctx, runKey, before)).To(Succeed())

			// A stable Run's status shouldn't change resourceVersion on a
			// further reconcile -- see the DeepEqual/no-write short-circuit
			// in Reconcile. This is what proves the controller doesn't spin
			// forever rewriting identical status once nothing is left to do.
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: runKey})
			Expect(err).NotTo(HaveOccurred())

			after := &topologyv1alpha1.Run{}
			Expect(k8sClient.Get(ctx, runKey, after)).To(Succeed())
			Expect(after.ResourceVersion).To(Equal(before.ResourceVersion))
		})
	})

	Context("When the referenced Topology does not exist", func() {
		const (
			runName   = "run-ctrl-missing-topology-run"
			namespace = "default"
		)
		runKey := types.NamespacedName{Name: runName, Namespace: namespace}

		BeforeEach(func() {
			run := &topologyv1alpha1.Run{
				ObjectMeta: metav1.ObjectMeta{Name: runName, Namespace: namespace},
				Spec: topologyv1alpha1.RunSpec{
					TopologyRef: topologyv1alpha1.TopologyReference{Name: "run-ctrl-does-not-exist"},
				},
			}
			Expect(k8sClient.Create(ctx, run)).To(Succeed())
		})

		AfterEach(func() {
			Expect(k8sClient.Delete(ctx, &topologyv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: runName, Namespace: namespace}})).To(Succeed())
			// The Topology was never created in this Context, so no
			// corresponding delete here.
		})

		It("reaches Failed with a TopologyNotFound condition, not an error or a silent no-op", func() {
			run := reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseFailed)

			readyCond := meta.FindStatusCondition(run.Status.Conditions, conditionTypeReady)
			Expect(readyCond).NotTo(BeNil())
			Expect(readyCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(readyCond.Reason).To(Equal(reasonTopologyNotFound))

			resolvedCond := meta.FindStatusCondition(run.Status.Conditions, conditionTypeTopologyResolved)
			Expect(resolvedCond).NotTo(BeNil())
			Expect(resolvedCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(resolvedCond.Reason).To(Equal(reasonTopologyNotFound))
		})

		It("self-heals to Ready once the missing Topology is created", func() {
			reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseFailed)

			By("creating the previously-missing Topology")
			topology := &topologyv1alpha1.Topology{
				ObjectMeta: metav1.ObjectMeta{Name: "run-ctrl-does-not-exist", Namespace: namespace},
				Spec: topologyv1alpha1.TopologySpec{
					Shape: topologyv1alpha1.TopologyShapeSequential,
					Steps: []topologyv1alpha1.TopologyStep{
						{Name: "only-step", Agent: topologyv1alpha1.AgentSpec{Instructions: "do the thing"}},
					},
				},
			}
			Expect(k8sClient.Create(ctx, topology)).To(Succeed())
			DeferCleanup(func() {
				Expect(k8sClient.Delete(ctx, topology)).To(Succeed())
			})

			// This test calls Reconcile directly rather than running a live
			// manager, so it doesn't exercise the Topology watch itself
			// (SetupWithManager's Watches(...) wiring) -- that's covered by
			// live verification against the real cluster instead. What
			// this proves is that validateTopologyRef's re-validation logic
			// really does flip a Failed Run back to Ready once its
			// topologyRef starts resolving, which is the behavior that
			// watch is responsible for triggering.
			run := reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseReady)

			readyCond := meta.FindStatusCondition(run.Status.Conditions, conditionTypeReady)
			Expect(readyCond).NotTo(BeNil())
			Expect(readyCond.Status).To(Equal(metav1.ConditionTrue))
		})
	})

	Context("When the referenced Topology has duplicate step names", func() {
		const (
			topologyName = "run-ctrl-dup-steps-topology"
			runName      = "run-ctrl-dup-steps-run"
			namespace    = "default"
		)
		runKey := types.NamespacedName{Name: runName, Namespace: namespace}

		BeforeEach(func() {
			// The CRD schema can't reject this at admission time -- OpenAPI
			// validation has no "unique among siblings in a list"
			// constraint (see TopologyStep.Name's comment in
			// topology_types.go) -- so it's a legal Create, and it's this
			// controller's job to catch it during validation.
			topology := &topologyv1alpha1.Topology{
				ObjectMeta: metav1.ObjectMeta{Name: topologyName, Namespace: namespace},
				Spec: topologyv1alpha1.TopologySpec{
					Shape: topologyv1alpha1.TopologyShapeSequential,
					Steps: []topologyv1alpha1.TopologyStep{
						{Name: "duplicate", Agent: topologyv1alpha1.AgentSpec{Instructions: "first"}},
						{Name: "duplicate", Agent: topologyv1alpha1.AgentSpec{Instructions: "second"}},
					},
				},
			}
			Expect(k8sClient.Create(ctx, topology)).To(Succeed())

			run := &topologyv1alpha1.Run{
				ObjectMeta: metav1.ObjectMeta{Name: runName, Namespace: namespace},
				Spec: topologyv1alpha1.RunSpec{
					TopologyRef: topologyv1alpha1.TopologyReference{Name: topologyName},
				},
			}
			Expect(k8sClient.Create(ctx, run)).To(Succeed())
		})

		AfterEach(func() {
			Expect(k8sClient.Delete(ctx, &topologyv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: runName, Namespace: namespace}})).To(Succeed())
			Expect(k8sClient.Delete(ctx, &topologyv1alpha1.Topology{ObjectMeta: metav1.ObjectMeta{Name: topologyName, Namespace: namespace}})).To(Succeed())
		})

		It("reaches Failed with a TopologyInvalid condition", func() {
			run := reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseFailed)

			resolvedCond := meta.FindStatusCondition(run.Status.Conditions, conditionTypeTopologyResolved)
			Expect(resolvedCond).NotTo(BeNil())
			Expect(resolvedCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(resolvedCond.Reason).To(Equal(reasonTopologyInvalid))
		})
	})
})
