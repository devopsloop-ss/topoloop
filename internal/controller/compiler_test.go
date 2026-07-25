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
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	topologyv1alpha1 "github.com/devopsloop-ss/weaverloop/api/v1alpha1"
)

// compileWorkflow is a pure function (no cluster access -- see its doc
// comment in compiler.go), so this file tests it directly with plain Go
// "testing", rather than through the Ginkgo/envtest suite
// (suite_test.go/run_controller_test.go) -- there's no Kubernetes API
// server interaction here worth paying envtest's startup cost for.

func sequentialTopology(steps ...topologyv1alpha1.TopologyStep) *topologyv1alpha1.Topology {
	return &topologyv1alpha1.Topology{
		ObjectMeta: metav1.ObjectMeta{Name: "compiler-test-topology", Namespace: "default"},
		Spec: topologyv1alpha1.TopologySpec{
			Shape: topologyv1alpha1.TopologyShapeSequential,
			Steps: steps,
		},
	}
}

func testRun(input string) *topologyv1alpha1.Run {
	return &topologyv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{Name: "compiler-test-run", Namespace: "default"},
		Spec: topologyv1alpha1.RunSpec{
			TopologyRef: topologyv1alpha1.TopologyReference{Name: "compiler-test-topology"},
			Input:       input,
		},
	}
}

// firstParamValue reads the "value" field of the first entry in a
// []argoParameter-shaped slice found at the given path -- a small helper
// because unstructured's Nested* functions only walk map keys, not slice
// indices, so a path like "parameters", "0", "value" doesn't work directly.
func firstParamValue(t *testing.T, obj map[string]interface{}, fields ...string) string {
	t.Helper()
	params, found, err := unstructured.NestedSlice(obj, fields...)
	if err != nil || !found || len(params) == 0 {
		t.Fatalf("no parameters found at %v: found=%v err=%v", fields, found, err)
	}
	p, ok := params[0].(map[string]interface{})
	if !ok {
		t.Fatalf("parameters[0] at %v was not a map: %#v", fields, params[0])
	}
	v, _, _ := unstructured.NestedString(p, "value")
	return v
}

// namedParamValue is firstParamValue's counterpart for looking a parameter
// (or env var -- same Name/Value shape) up by name rather than always
// taking the first entry.
func namedParamValue(t *testing.T, params []interface{}, name string) string {
	t.Helper()
	for _, raw := range params {
		p, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		if n, _, _ := unstructured.NestedString(p, "name"); n == name {
			v, _, _ := unstructured.NestedString(p, "value")
			return v
		}
	}
	t.Fatalf("no entry named %q found in %#v", name, params)
	return ""
}

// templatesByName re-indexes a compiled Workflow's spec.templates by name,
// the shape most assertions below want to query against.
func templatesByName(t *testing.T, u *unstructured.Unstructured) map[string]map[string]interface{} {
	t.Helper()
	rawTemplates, found, err := unstructured.NestedSlice(u.Object, "spec", "templates")
	if err != nil || !found {
		t.Fatalf("spec.templates missing or malformed: found=%v err=%v", found, err)
	}
	out := make(map[string]map[string]interface{}, len(rawTemplates))
	for _, raw := range rawTemplates {
		tmpl, ok := raw.(map[string]interface{})
		if !ok {
			t.Fatalf("template entry was not a map: %#v", raw)
		}
		name, _, _ := unstructured.NestedString(tmpl, "name")
		out[name] = tmpl
	}
	return out
}

func TestCompileWorkflow_SequentialChainsStepsInOrder(t *testing.T) {
	topology := sequentialTopology(
		topologyv1alpha1.TopologyStep{Name: "summarize", Agent: topologyv1alpha1.AgentSpec{Model: "llama3.2:3b", Instructions: "Summarize the input."}},
		topologyv1alpha1.TopologyStep{Name: "critique", Agent: topologyv1alpha1.AgentSpec{Model: "llama3.2:3b", Instructions: "Critique the summary."}},
		topologyv1alpha1.TopologyStep{Name: "refine", Agent: topologyv1alpha1.AgentSpec{Model: "llama3.2:3b", Instructions: "Refine it."}},
	)
	run := testRun("some document text")

	u, err := compileWorkflow(run, topology, CompileOptions{})
	if err != nil {
		t.Fatalf("compileWorkflow returned an unexpected error: %v", err)
	}

	// Basic object identity: right GVK, right namespace, a deterministic
	// name derived from the Run (see workflowNameFor's doc comment for why
	// it has to be deterministic, not metadata.generateName), and the
	// labels workflowToRunRequests (run_controller.go) needs to map a
	// Workflow watch event back to this Run.
	if gvk := u.GroupVersionKind(); gvk != workflowGVK {
		t.Errorf("GVK = %v, want %v", gvk, workflowGVK)
	}
	if ns := u.GetNamespace(); ns != defaultArgoNamespace {
		t.Errorf("namespace = %q, want %q (CompileOptions{} should default it)", ns, defaultArgoNamespace)
	}
	if gn := u.GetName(); gn != workflowNameFor(run) {
		t.Errorf("name = %q, want %q", gn, workflowNameFor(run))
	}
	// Compiling the same Run twice must produce the same Workflow name --
	// this is exactly the property ArgoWorkflowRunner.Submit's
	// AlreadyExists handling relies on to be safe against retries.
	if u2, err := compileWorkflow(run, topology, CompileOptions{}); err != nil || u2.GetName() != u.GetName() {
		t.Errorf("compileWorkflow is not deterministic: second call got name %q (err=%v), want %q", u2.GetName(), err, u.GetName())
	}
	labels := u.GetLabels()
	if labels[workflowRunLabel] != run.Name || labels[workflowRunNamespaceLabel] != run.Namespace {
		t.Errorf("labels = %v, want %s=%s and %s=%s", labels, workflowRunLabel, run.Name, workflowRunNamespaceLabel, run.Namespace)
	}

	entrypoint, _, _ := unstructured.NestedString(u.Object, "spec", "entrypoint")
	if entrypoint != "main" {
		t.Errorf("spec.entrypoint = %q, want %q", entrypoint, "main")
	}

	// The Run's own input must seed the workflow-level "input" argument --
	// this is what the first step's context argument references. Navigated
	// by hand (rather than unstructured.NestedString with a numeric path
	// segment) because unstructured's Nested* helpers only walk maps, not
	// slice indices.
	workflowInput := firstParamValue(t, u.Object, "spec", "arguments", "parameters")
	if workflowInput != run.Spec.Input {
		t.Errorf(`spec.arguments.parameters[0].value = %q, want %q`, workflowInput, run.Spec.Input)
	}

	templates := templatesByName(t, u)
	main, ok := templates["main"]
	if !ok {
		t.Fatal(`no "main" template found`)
	}
	mainSteps, _, _ := unstructured.NestedSlice(main, "steps")
	if len(mainSteps) != len(topology.Spec.Steps) {
		t.Fatalf("main template has %d step groups, want %d (one per TopologyStep)", len(mainSteps), len(topology.Spec.Steps))
	}

	// "main" must re-export the *last* step's result as its own output --
	// load-bearing, not cosmetic: Argo only captures a script step's stdout
	// as outputs.result if something references it, and nothing else
	// references the final step's (see argoOutputs' doc comment in
	// argo_types.go -- found the hard way during live verification, when
	// the last step's output came back empty).
	mainOutputs, found, err := unstructured.NestedSlice(main, "outputs", "parameters")
	if err != nil || !found || len(mainOutputs) == 0 {
		t.Fatalf("main template declares no outputs.parameters: found=%v err=%v", found, err)
	}
	lastStepRef := "{{steps." + stepTemplateName(len(topology.Spec.Steps)-1) + ".outputs.result}}"
	mainOut, ok := mainOutputs[0].(map[string]interface{})
	if !ok {
		t.Fatalf("main outputs.parameters[0] was not a map: %#v", mainOutputs[0])
	}
	if name, _, _ := unstructured.NestedString(mainOut, "name"); name != "result" {
		t.Errorf(`main outputs.parameters[0].name = %q, want "result"`, name)
	}
	if from, _, _ := unstructured.NestedString(mainOut, "valueFrom", "parameter"); from != lastStepRef {
		t.Errorf("main outputs.parameters[0].valueFrom.parameter = %q, want %q (the final step's captured result)", from, lastStepRef)
	}

	for i, wantStep := range topology.Spec.Steps {
		templateName := stepTemplateName(i)
		stepTemplate, ok := templates[templateName]
		if !ok {
			t.Fatalf("no template named %q for TopologyStep[%d] (%q)", templateName, i, wantStep.Name)
		}

		// Every step group is a single-entry slice -- see argoTemplate.Steps's
		// doc comment (argo_types.go) for why that's what makes this
		// Workflow execute strictly sequentially rather than any parallel
		// steps.
		group, ok := mainSteps[i].([]interface{})
		if !ok || len(group) != 1 {
			t.Fatalf("main.steps[%d] is not a single-entry group: %#v", i, mainSteps[i])
		}
		call, ok := group[0].(map[string]interface{})
		if !ok {
			t.Fatalf("main.steps[%d][0] was not a map: %#v", i, group[0])
		}

		calledTemplate, _, _ := unstructured.NestedString(call, "template")
		if calledTemplate != templateName {
			t.Errorf("main.steps[%d][0].template = %q, want %q", i, calledTemplate, templateName)
		}

		callArgs, _, _ := unstructured.NestedSlice(call, "arguments", "parameters")
		gotArgs := map[string]string{}
		for _, raw := range callArgs {
			p := raw.(map[string]interface{})
			name, _, _ := unstructured.NestedString(p, "name")
			value, _, _ := unstructured.NestedString(p, "value")
			gotArgs[name] = value
		}

		if gotArgs["model"] != wantStep.Agent.Model {
			t.Errorf("step[%d] model arg = %q, want %q", i, gotArgs["model"], wantStep.Agent.Model)
		}
		if gotArgs["instructions"] != wantStep.Agent.Instructions {
			t.Errorf("step[%d] instructions arg = %q, want %q", i, gotArgs["instructions"], wantStep.Agent.Instructions)
		}

		// This is the actual data-flow assertion: step 0's context must
		// come from the workflow's own input parameter; every later step's
		// context must reference the *immediately preceding* step's
		// captured output, by that step's own Argo step name -- this is
		// the mechanism (not just "both steps ran") that makes step N+1
		// actually receive step N's output.
		wantContext := "{{workflow.parameters.input}}"
		if i > 0 {
			wantContext = "{{steps." + stepTemplateName(i-1) + ".outputs.result}}"
		}
		if gotArgs["context"] != wantContext {
			t.Errorf("step[%d] context arg = %q, want %q", i, gotArgs["context"], wantContext)
		}

		// The step's own template must declare a script (not a container),
		// with env vars threading the same three parameters in via
		// os.environ rather than string interpolation into the script body
		// -- see ollamaStepScript's doc comment for why.
		envList, _, _ := unstructured.NestedSlice(stepTemplate, "script", "env")
		env := map[string]string{}
		for _, raw := range envList {
			e := raw.(map[string]interface{})
			name, _, _ := unstructured.NestedString(e, "name")
			value, _, _ := unstructured.NestedString(e, "value")
			env[name] = value
		}
		if env["WEAVERLOOP_MODEL"] != "{{inputs.parameters.model}}" {
			t.Errorf("step[%d] WEAVERLOOP_MODEL env = %q, want the inputs.parameters.model placeholder", i, env["WEAVERLOOP_MODEL"])
		}
		if env["WEAVERLOOP_INSTRUCTIONS"] != "{{inputs.parameters.instructions}}" {
			t.Errorf("step[%d] WEAVERLOOP_INSTRUCTIONS env = %q, want the inputs.parameters.instructions placeholder", i, env["WEAVERLOOP_INSTRUCTIONS"])
		}
		if env["WEAVERLOOP_CONTEXT"] != "{{inputs.parameters.context}}" {
			t.Errorf("step[%d] WEAVERLOOP_CONTEXT env = %q, want the inputs.parameters.context placeholder", i, env["WEAVERLOOP_CONTEXT"])
		}
		if env["WEAVERLOOP_OLLAMA_HOST"] != defaultOllamaHost {
			t.Errorf("step[%d] WEAVERLOOP_OLLAMA_HOST env = %q, want %q", i, env["WEAVERLOOP_OLLAMA_HOST"], defaultOllamaHost)
		}
	}
}

func TestCompileWorkflow_EmptyModelFallsBackToDefault(t *testing.T) {
	topology := sequentialTopology(
		topologyv1alpha1.TopologyStep{Name: "only-step", Agent: topologyv1alpha1.AgentSpec{Instructions: "do the thing"}},
	)
	run := testRun("input")

	u, err := compileWorkflow(run, topology, CompileOptions{})
	if err != nil {
		t.Fatalf("compileWorkflow returned an unexpected error: %v", err)
	}

	main := templatesByName(t, u)["main"]
	mainSteps, _, _ := unstructured.NestedSlice(main, "steps")
	group := mainSteps[0].([]interface{})
	call := group[0].(map[string]interface{})
	callArgs, _, _ := unstructured.NestedSlice(call, "arguments", "parameters")

	model := namedParamValue(t, callArgs, "model")
	if model != defaultModel {
		t.Errorf("model arg = %q, want package default %q", model, defaultModel)
	}
}

func TestCompileWorkflow_OptionsOverrideDefaults(t *testing.T) {
	topology := sequentialTopology(
		topologyv1alpha1.TopologyStep{Name: "only-step", Agent: topologyv1alpha1.AgentSpec{Instructions: "do the thing"}},
	)
	run := testRun("input")

	opts := CompileOptions{
		Namespace:          "custom-argo-ns",
		ServiceAccountName: "custom-sa",
		OllamaHost:         "custom-host:1234",
		DefaultModel:       "custom-model:1b",
	}
	u, err := compileWorkflow(run, topology, opts)
	if err != nil {
		t.Fatalf("compileWorkflow returned an unexpected error: %v", err)
	}

	if got := u.GetNamespace(); got != opts.Namespace {
		t.Errorf("namespace = %q, want %q", got, opts.Namespace)
	}
	sa, _, _ := unstructured.NestedString(u.Object, "spec", "serviceAccountName")
	if sa != opts.ServiceAccountName {
		t.Errorf("serviceAccountName = %q, want %q", sa, opts.ServiceAccountName)
	}

	templates := templatesByName(t, u)
	main := templates["main"]
	mainSteps, _, _ := unstructured.NestedSlice(main, "steps")
	group := mainSteps[0].([]interface{})
	call := group[0].(map[string]interface{})
	callArgs, _, _ := unstructured.NestedSlice(call, "arguments", "parameters")

	model := namedParamValue(t, callArgs, "model")
	if model != opts.DefaultModel {
		t.Errorf("model arg = %q, want overridden default %q", model, opts.DefaultModel)
	}

	stepTemplate := templates[stepTemplateName(0)]
	envList, _, _ := unstructured.NestedSlice(stepTemplate, "script", "env")
	host := namedParamValue(t, envList, "WEAVERLOOP_OLLAMA_HOST")
	if host != opts.OllamaHost {
		t.Errorf("WEAVERLOOP_OLLAMA_HOST env = %q, want overridden host %q", host, opts.OllamaHost)
	}
}

func TestCompileWorkflow_RejectsNonSequentialShapes(t *testing.T) {
	for _, shape := range []topologyv1alpha1.TopologyShape{
		topologyv1alpha1.TopologyShapeHierarchical,
		topologyv1alpha1.TopologyShapeHubAndSpoke,
		topologyv1alpha1.TopologyShapeHybrid,
	} {
		t.Run(string(shape), func(t *testing.T) {
			topology := &topologyv1alpha1.Topology{
				ObjectMeta: metav1.ObjectMeta{Name: "non-sequential", Namespace: "default"},
				Spec: topologyv1alpha1.TopologySpec{
					Shape: shape,
					Steps: []topologyv1alpha1.TopologyStep{
						{Name: "only-step", Agent: topologyv1alpha1.AgentSpec{Instructions: "do the thing"}},
					},
				},
			}
			_, err := compileWorkflow(testRun("input"), topology, CompileOptions{})
			if err == nil {
				t.Fatalf("compileWorkflow returned no error for shape %q, want ErrUnsupportedShape", shape)
			}
			if !errors.Is(err, ErrUnsupportedShape) {
				t.Errorf("compileWorkflow error = %v, want it to wrap ErrUnsupportedShape", err)
			}
		})
	}
}

func TestCompileWorkflow_RejectsEmptySteps(t *testing.T) {
	topology := sequentialTopology() // no steps
	_, err := compileWorkflow(testRun("input"), topology, CompileOptions{})
	if err == nil {
		t.Fatal("compileWorkflow returned no error for a Topology with zero steps")
	}
}
