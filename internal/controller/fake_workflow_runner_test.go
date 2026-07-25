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

	topologyv1alpha1 "github.com/devopsloop-ss/weaverloop/api/v1alpha1"
)

// fakeWorkflowRunner is the WorkflowRunner (see workflow_runner.go)
// run_controller_test.go injects in place of ArgoWorkflowRunner. It exists
// so this file's envtest-based tests can exercise RunReconciler's full
// Ready->Running->Succeeded/Failed state machine without a real Argo
// Workflow CRD installed in envtest -- see WorkflowRunner's doc comment for
// why that CRD isn't (and shouldn't need to be) there.
//
// Submit still calls the real compileWorkflow rather than faking that part
// too -- so a test asserting a non-Sequential Topology fails the Run
// exercises the actual production ErrUnsupportedShape path end-to-end
// through the reconciler, not a hand-rolled stand-in for it. It just never
// hands the result to a real API server: it stores it and returns a
// synthetic name, and Status reports back whatever the test has since
// staged in .reports for that name -- letting a test simulate Argo's own
// asynchronous progress (Running -> partial step outputs -> Succeeded/
// Failed) by mutating .reports between Reconcile calls, the same way a real
// Workflow's status would change between watch events.
type fakeWorkflowRunner struct {
	submitErr error // if set, Submit returns this error without compiling anything
	reports   map[string]WorkflowReport
	nextID    int
}

func newFakeWorkflowRunner() *fakeWorkflowRunner {
	return &fakeWorkflowRunner{reports: map[string]WorkflowReport{}}
}

func (f *fakeWorkflowRunner) Submit(_ context.Context, run *topologyv1alpha1.Run, topology *topologyv1alpha1.Topology) (string, error) {
	if f.submitErr != nil {
		return "", f.submitErr
	}
	// Real compilation (see the doc comment above) -- discards the result,
	// keeping only the fact that it succeeded or the error it returned.
	if _, err := compileWorkflow(run, topology, CompileOptions{}); err != nil {
		return "", err
	}
	f.nextID++
	name := fmt.Sprintf("%s-fake-%d", run.Name, f.nextID)
	f.reports[name] = WorkflowReport{Phase: topologyv1alpha1.RunPhaseRunning}
	return name, nil
}

func (f *fakeWorkflowRunner) Status(_ context.Context, workflowName string) (WorkflowReport, bool, error) {
	report, found := f.reports[workflowName]
	return report, found, nil
}
