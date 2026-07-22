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
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	topologyv1alpha1 "github.com/devopsloop-ss/topoloop/api/v1alpha1"
)

var _ = Describe("Run Controller", func() {
	Context("When reconciling a resource", func() {
		const (
			resourceName      = "test-resource"
			resourceNamespace = "default"
		)

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{
			Name:      resourceName,
			Namespace: resourceNamespace,
		}
		run := &topologyv1alpha1.Run{}

		BeforeEach(func() {
			By("creating the custom resource for the Kind Run")
			err := k8sClient.Get(ctx, typeNamespacedName, run)
			if err != nil && errors.IsNotFound(err) {
				resource := &topologyv1alpha1.Run{
					ObjectMeta: metav1.ObjectMeta{
						Name:      resourceName,
						Namespace: resourceNamespace,
					},
					// spec.topologyRef is +required in the CRD schema (see
					// api/v1alpha1/run_types.go) -- the envtest API server
					// this test runs against enforces that schema for real,
					// so a Create with a zero-value Spec would be rejected
					// before Reconcile ever ran. Note this Run's
					// topologyRef doesn't need to resolve to a real
					// Topology object for *this* test: the stub Reconcile
					// in this scaffold ticket (#2) never looks past
					// r.Get-ing the Run itself. A real resolve-and-compile
					// test belongs with ticket #3's reconciler logic.
					Spec: topologyv1alpha1.RunSpec{
						TopologyRef: topologyv1alpha1.TopologyReference{
							Name: "some-topology",
						},
					},
				}
				Expect(k8sClient.Create(ctx, resource)).To(Succeed())
			}
		})

		AfterEach(func() {
			// TODO(user): Cleanup logic after each test, like removing the resource instance.
			resource := &topologyv1alpha1.Run{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())

			By("Cleanup the specific resource instance Run")
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
		})
		It("should successfully reconcile the resource", func() {
			By("Reconciling the created resource")
			controllerReconciler := &RunReconciler{
				Client: k8sClient,
				Scheme: k8sClient.Scheme(),
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())
			// TODO(user): Add more specific assertions depending on your controller's reconciliation logic.
			// Example: If you expect a certain status condition after reconciliation, verify it here.
		})
	})
})
