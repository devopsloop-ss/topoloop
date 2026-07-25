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

	topologyv1alpha1 "github.com/devopsloop-ss/weaverloop/api/v1alpha1"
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
	var fakeRunner *fakeWorkflowRunner

	BeforeEach(func() {
		reconciler.Client = k8sClient
		reconciler.Scheme = k8sClient.Scheme()
		// A fresh fakeWorkflowRunner (see fake_workflow_runner_test.go) per
		// test -- this ticket's (#4) seam onto Argo, standing in for
		// ArgoWorkflowRunner so these tests don't need a real Argo Workflow
		// CRD in envtest. Contexts below that never make it past Failed
		// pre-submission (topology-not-found, duplicate-step-names) never
		// actually call it, but it's cheap enough to always provide.
		fakeRunner = newFakeWorkflowRunner()
		reconciler.WorkflowRunner = fakeRunner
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

		It("proceeds past Ready on the next reconcile: submits a Workflow and moves to Running", func() {
			// This is ticket #4's change to ticket #3's original behavior:
			// Ready is no longer where the state machine stops (see the
			// Reconcile doc comment in run_controller.go) -- reaching it
			// now means "validated; about to submit" rather than "done".
			reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseReady)

			run := reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseRunning)

			Expect(run.Status.WorkflowName).NotTo(BeEmpty())
			Expect(run.Status.StartTime).NotTo(BeNil())
			// One StepResult per TopologyStep, in topology order, all
			// starting Pending -- see submitWorkflow's doc comment for why
			// this has to happen at submission time rather than being
			// derived later from Argo's own node names.
			Expect(run.Status.Steps).To(HaveLen(2))
			Expect(run.Status.Steps[0].Name).To(Equal("summarize"))
			Expect(run.Status.Steps[0].Phase).To(Equal(topologyv1alpha1.RunPhasePending))
			Expect(run.Status.Steps[1].Name).To(Equal("critique"))

			submittedCond := meta.FindStatusCondition(run.Status.Conditions, conditionTypeWorkflowSubmitted)
			Expect(submittedCond).NotTo(BeNil())
			Expect(submittedCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(submittedCond.Reason).To(Equal(reasonWorkflowSubmitted))
		})

		It("is idempotent once Succeeded: re-reconciling makes no further writes", func() {
			run := reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseRunning)

			// Simulate Argo reporting both steps finished -- see
			// fakeWorkflowRunner's doc comment for why mutating .reports
			// between Reconcile calls is how these tests stand in for
			// watch-driven Workflow status changes.
			fakeRunner.reports[run.Status.WorkflowName] = WorkflowReport{
				Phase: topologyv1alpha1.RunPhaseSucceeded,
				Steps: []WorkflowStepUpdate{
					{Index: 0, Phase: topologyv1alpha1.RunPhaseSucceeded, Output: "a summary"},
					{Index: 1, Phase: topologyv1alpha1.RunPhaseSucceeded, Output: "a critique"},
				},
			}

			run = reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseSucceeded)
			Expect(run.Status.CompletionTime).NotTo(BeNil())

			before := &topologyv1alpha1.Run{}
			Expect(k8sClient.Get(ctx, runKey, before)).To(Succeed())

			// A stable, terminal Run's status shouldn't change
			// resourceVersion on a further reconcile -- see the
			// DeepEqual/no-write short-circuit in Reconcile. This is what
			// proves the controller doesn't spin forever rewriting
			// identical status once a Run has actually finished -- the same
			// guarantee ticket #3 proved at Ready, now proved at the phase
			// that's actually terminal once ticket #4's logic is in play.
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: runKey})
			Expect(err).NotTo(HaveOccurred())

			after := &topologyv1alpha1.Run{}
			Expect(k8sClient.Get(ctx, runKey, after)).To(Succeed())
			Expect(after.ResourceVersion).To(Equal(before.ResourceVersion))
		})

		It("threads each step's Argo-reported output into the matching Run.status.steps entry", func() {
			// A unit-level proof that the reconciler's wiring correctly
			// copies WorkflowReport.Steps onto Run.status.steps by index --
			// i.e. that data flowing out of Argo genuinely lands on the
			// right step, not just that some Succeeded phase gets set. The
			// deeper claim -- that step two's *input* genuinely came from
			// step one's *output* inside the real compiled Workflow -- is
			// what compiler_test.go's context-argument assertions cover on
			// the compile side, and what live verification against the
			// minikube cluster proves end-to-end (see the PR description).
			run := reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseRunning)

			fakeRunner.reports[run.Status.WorkflowName] = WorkflowReport{
				Phase: topologyv1alpha1.RunPhaseRunning,
				Steps: []WorkflowStepUpdate{
					{Index: 0, Phase: topologyv1alpha1.RunPhaseSucceeded, Output: "step zero output"},
				},
			}
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: runKey})
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.Get(ctx, runKey, run)).To(Succeed())
			Expect(run.Status.Phase).To(Equal(topologyv1alpha1.RunPhaseRunning), "workflow-level phase should stay Running while only step 0 has finished")
			Expect(run.Status.Steps[0].Phase).To(Equal(topologyv1alpha1.RunPhaseSucceeded))
			Expect(run.Status.Steps[0].Output).To(Equal("step zero output"))
			Expect(run.Status.Steps[1].Phase).To(Equal(topologyv1alpha1.RunPhasePending), "step 1 hasn't been reported on yet")
		})

		It("reaches Failed, not a hang or a crash, when the submitted Workflow fails at runtime", func() {
			// Simulates the "bad model name" failure path the ticket's done
			// criteria call out explicitly -- see argo_workflow_runner.go's
			// mapWorkflowPhase/extractStepUpdates for how a real Argo
			// Workflow's Failed phase and per-node failure message get
			// translated into exactly this WorkflowReport shape.
			run := reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseRunning)

			fakeRunner.reports[run.Status.WorkflowName] = WorkflowReport{
				Phase:   topologyv1alpha1.RunPhaseFailed,
				Message: `step-0: ollama request failed: HTTP 404: model "does-not-exist" not found`,
				Steps: []WorkflowStepUpdate{
					{Index: 0, Phase: topologyv1alpha1.RunPhaseFailed},
				},
			}

			run = reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseFailed)
			Expect(run.Status.CompletionTime).NotTo(BeNil())
			Expect(run.Status.Steps[0].Phase).To(Equal(topologyv1alpha1.RunPhaseFailed))

			readyCond := meta.FindStatusCondition(run.Status.Conditions, conditionTypeReady)
			Expect(readyCond).NotTo(BeNil())
			Expect(readyCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(readyCond.Reason).To(Equal(reasonWorkflowFailed))
			Expect(readyCond.Message).To(ContainSubstring("does-not-exist"))

			By("confirming this Failed Run does not self-heal or keep churning")
			before := &topologyv1alpha1.Run{}
			Expect(k8sClient.Get(ctx, runKey, before)).To(Succeed())
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: runKey})
			Expect(err).NotTo(HaveOccurred())
			after := &topologyv1alpha1.Run{}
			Expect(k8sClient.Get(ctx, runKey, after)).To(Succeed())
			Expect(after.ResourceVersion).To(Equal(before.ResourceVersion), "a Failed Run whose Workflow already ran shouldn't keep rewriting its own status")
		})

		It("reaches Failed when the submitted Workflow disappears out-of-band", func() {
			run := reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseRunning)
			delete(fakeRunner.reports, run.Status.WorkflowName)

			run = reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseFailed)
			submittedCond := meta.FindStatusCondition(run.Status.Conditions, conditionTypeWorkflowSubmitted)
			Expect(submittedCond).NotTo(BeNil())
			Expect(submittedCond.Reason).To(Equal(reasonWorkflowMissing))
		})
	})

	Context("When the referenced Topology's shape is not Sequential", func() {
		const (
			topologyName = "run-ctrl-unsupported-shape-topology"
			runName      = "run-ctrl-unsupported-shape-run"
			namespace    = "default"
		)
		runKey := types.NamespacedName{Name: runName, Namespace: namespace}

		BeforeEach(func() {
			// Hierarchical/HubAndSpoke/Hybrid are all legal per the CRD
			// schema's Enum (topology_types.go) -- this ticket's compiler
			// only has to reject them cleanly, not implement them (see
			// ROADMAP.md Phase 2 and this ticket's scope boundary).
			topology := &topologyv1alpha1.Topology{
				ObjectMeta: metav1.ObjectMeta{Name: topologyName, Namespace: namespace},
				Spec: topologyv1alpha1.TopologySpec{
					Shape: topologyv1alpha1.TopologyShapeHierarchical,
					Steps: []topologyv1alpha1.TopologyStep{
						{Name: "only-step", Agent: topologyv1alpha1.AgentSpec{Instructions: "do the thing"}},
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

		It("reaches Failed with a ShapeUnsupported condition instead of panicking or submitting anything", func() {
			// TopologyRef itself resolves fine (Hierarchical is a
			// schema-valid shape) -- validation passes, the Run reaches
			// Ready, and only submitWorkflow's call into
			// r.WorkflowRunner.Submit (which, via fakeWorkflowRunner, calls
			// the real compileWorkflow) discovers the shape is unsupported.
			run := reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseFailed)
			Expect(run.Status.WorkflowName).To(BeEmpty(), "nothing should have been submitted")

			submittedCond := meta.FindStatusCondition(run.Status.Conditions, conditionTypeWorkflowSubmitted)
			Expect(submittedCond).NotTo(BeNil())
			Expect(submittedCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(submittedCond.Reason).To(Equal(reasonShapeUnsupported))
		})

		It("settles at Failed rather than churning Failed->Ready->Failed forever", func() {
			// The regression this guards against was observed live on the
			// minikube cluster: the Failed-before-submission self-heal
			// re-validates the Topology, which *resolves and is
			// well-formed* (Hierarchical is schema-valid), so the Run
			// flipped back to Ready -- only for the next submission attempt
			// to hit ErrUnsupportedShape and fail it again, forever, with a
			// status write on every hop. The fix (see the Failed case in
			// run_controller.go's Reconcile) only lets the self-heal
			// re-Ready a Run whose Topology's shape would actually compile.
			reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseFailed)

			before := &topologyv1alpha1.Run{}
			Expect(k8sClient.Get(ctx, runKey, before)).To(Succeed())
			// Several passes, not just one: the churn loop needed two
			// reconciles per full lap (Failed->Ready, Ready->Failed), so a
			// single quiet call wouldn't prove it's actually gone.
			for i := 0; i < 4; i++ {
				_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: runKey})
				Expect(err).NotTo(HaveOccurred())
			}
			after := &topologyv1alpha1.Run{}
			Expect(k8sClient.Get(ctx, runKey, after)).To(Succeed())
			Expect(after.Status.Phase).To(Equal(topologyv1alpha1.RunPhaseFailed))
			Expect(after.ResourceVersion).To(Equal(before.ResourceVersion), "a ShapeUnsupported Run should go quiet at Failed, not keep rewriting status")
		})

		It("self-heals to Running once the Topology's shape is changed to Sequential", func() {
			// The flip side of the no-churn guarantee above: staying Failed
			// must not mean staying Failed *forever* if the Topology is
			// actually fixed -- the same watch-driven self-heal ticket #3
			// established for a missing Topology applies to an unsupported
			// shape too.
			reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseFailed)

			topology := &topologyv1alpha1.Topology{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: topologyName, Namespace: namespace}, topology)).To(Succeed())
			topology.Spec.Shape = topologyv1alpha1.TopologyShapeSequential
			Expect(k8sClient.Update(ctx, topology)).To(Succeed())

			run := reconcileUntilPhase(ctx, reconciler, runKey, topologyv1alpha1.RunPhaseRunning)
			Expect(run.Status.WorkflowName).NotTo(BeEmpty())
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
