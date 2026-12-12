package argoapplication

import (
	"testing"

	argoutils "github.com/argoproj/argo-cd/v3/applicationset/utils"
	"github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/dag-andersen/argocd-diff-preview/pkg/git"
	"github.com/dag-andersen/argocd-diff-preview/pkg/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"
)

func metadataResource(t *testing.T, manifest string) *ArgoResource {
	t.Helper()
	var object unstructured.Unstructured
	require.NoError(t, yaml.Unmarshal([]byte(manifest), &object))
	kind := Application
	if object.GetKind() == "ApplicationSet" {
		kind = ApplicationSet
	}
	return NewArgoResource(&object, kind, object.GetName(), object.GetName(), "apps.yaml", git.Target)
}

func TestMetadataSurvivesPreviewPatches(t *testing.T) {
	app := metadataResource(t, `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: standalone
  namespace: team-argocd
  labels: {team: platform}
spec:
  project: platform
  source: {repoURL: 'https://example.com/org/repo', targetRevision: main, path: workloads}
`)
	path := app.FileName
	app.CaptureMetadata(&path, nil)
	for range 2 {
		patched, err := PatchApplication("preview", *app, git.NewBranch("feature", git.Target), repository.Selector{Repo: "org/repo"}, nil)
		require.NoError(t, err)
		app = patched
		app.CaptureMetadata(&path, nil)
	}
	app.Yaml.SetName("run-target-standalone")
	app.Yaml.SetLabels(map[string]string{"team": "preview"})
	assert.Equal(t, "standalone", app.Metadata.Name)
	assert.Equal(t, "team-argocd", *app.Metadata.Namespace)
	assert.Equal(t, "platform", *app.Metadata.Project)
	assert.Equal(t, map[string]string{"team": "platform"}, app.Metadata.Labels)
	assert.Nil(t, app.Metadata.ApplicationSet)
	assert.Equal(t, "preview", app.Yaml.GetNamespace())
	project, _, _ := unstructured.NestedString(app.Yaml.Object, "spec", "project")
	assert.Equal(t, "default", project)
}

func TestGeneratedMetadataUsesArgoCDRenderer(t *testing.T) {
	for _, test := range []struct {
		name, namespace, project, expectedProject string
	}{
		{name: "static project", namespace: "team-argocd", project: "platform", expectedProject: "platform"},
		{name: "missing namespace and project"},
		{name: "templated project", namespace: "team-argocd", project: "{{.team}}", expectedProject: "platform"},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent := metadataResource(t, `apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata: {name: services}
spec:
  goTemplate: true
  generators:
    - list:
        elements: [{team: platform}]
  template:
    metadata:
      name: '{{.team}}-service'
      labels: {team: '{{.team}}'}
    spec:
      source: {repoURL: 'https://example.com/org/repo', targetRevision: main, path: workloads}
      destination: {server: 'https://kubernetes.default.svc', namespace: workloads}
`)
			if test.namespace != "" {
				parent.Yaml.SetNamespace(test.namespace)
			}
			if test.project != "" {
				require.NoError(t, unstructured.SetNestedField(parent.Yaml.Object, test.project, "spec", "template", "spec", "project"))
			}
			path := parent.FileName
			parent.CaptureMetadata(&path, nil)
			patched, err := PatchApplication("preview", *parent, git.NewBranch("feature", git.Target), repository.Selector{Repo: "org/repo"}, nil)
			require.NoError(t, err)
			generation, err := patched.GenerationManifest()
			require.NoError(t, err)
			tmpl, _, err := unstructured.NestedMap(generation.Object, "spec", "template")
			require.NoError(t, err)
			var templateApp v1alpha1.Application
			require.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(tmpl, &templateApp))
			assert.Equal(t, "default", templateApp.Spec.Project)
			renderer := &argoutils.Render{}
			generated, err := renderer.RenderTemplateParams(&templateApp, nil, map[string]any{"team": "platform"}, true, nil)
			require.NoError(t, err)
			// Argo CD's GenerateApplications assigns the AppSet's namespace
			// after rendering, overriding template metadata.namespace.
			generated.Namespace = generation.GetNamespace()
			obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(generated)
			require.NoError(t, err)
			child := NewArgoResource(&unstructured.Unstructured{Object: obj}, Application, generated.Name, generated.Name, path, git.Target)
			child.CaptureGeneratedMetadata(patched)
			assert.Equal(t, "platform-service", child.Metadata.Name)
			assert.Equal(t, optionalString(test.namespace), child.Metadata.Namespace)
			assert.Equal(t, optionalString(test.expectedProject), child.Metadata.Project)
			assert.Equal(t, ResourceIdentity{Name: "services", Namespace: optionalString(test.namespace)}, *child.Metadata.ApplicationSet)
			assert.Equal(t, map[string]string{"team": "platform"}, child.Metadata.Labels)
			assert.NotContains(t, child.Yaml.GetAnnotations(), originalProjectAnnotation)
			annotations, _, _ := unstructured.NestedStringMap(patched.Yaml.Object, "spec", "template", "metadata", "annotations")
			assert.NotContains(t, annotations, originalProjectAnnotation, "generation must not mutate the patched input")
		})
	}
}

func TestGenerationMetadataDisabledAndReservedAnnotation(t *testing.T) {
	parent := metadataResource(t, `apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata: {name: services}
spec:
  template:
    metadata:
      annotations: {argocd-diff-preview/original-project: user-value}
    spec: {project: platform}
`)
	generation, err := parent.GenerationManifest()
	require.NoError(t, err)
	assert.Same(t, parent.Yaml, generation)
	parent.CaptureMetadata(nil, nil)
	_, err = parent.GenerationManifest()
	require.ErrorContains(t, err, "reserved for --output-app-metadata")
}

func TestGenerationMetadataOnlyTouchesGeneratorTemplates(t *testing.T) {
	parent := metadataResource(t, `apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata: {name: services}
spec:
  generators:
    - matrix:
        generators:
          - list:
              elements:
                - template: {spec: {project: arbitrary-parameter-data}}
            template:
              spec: {project: '{{.team}}'}
  template:
    metadata: {name: services}
    spec: {project: base-project}
`)
	parent.CaptureMetadata(nil, nil)
	require.NoError(t, parent.SetProjectToDefault())
	generation, err := parent.GenerationManifest()
	require.NoError(t, err)
	gs, _, _ := unstructured.NestedSlice(generation.Object, "spec", "generators")
	nested, _, _ := unstructured.NestedSlice(gs[0].(map[string]any), "matrix", "generators")
	generator := nested[0].(map[string]any)
	annotations, _, _ := unstructured.NestedStringMap(generator, "template", "metadata", "annotations")
	assert.Equal(t, "{{.team}}", annotations[originalProjectAnnotation])
	elements, _, _ := unstructured.NestedSlice(generator, "list", "elements")
	assert.Equal(t, map[string]any{"template": map[string]any{"spec": map[string]any{"project": "arbitrary-parameter-data"}}}, elements[0])
}

func TestGeneratedProjectIsUnknownWhenTemplatePatchRemovesMarker(t *testing.T) {
	parent := metadataResource(t, `kind: ApplicationSet
metadata: {name: services, namespace: original}
spec:
  template:
    spec: {project: platform}
`)
	parent.CaptureMetadata(nil, nil)
	child := metadataResource(t, `kind: Application
metadata: {name: api, namespace: preview}
spec: {project: default}
`)
	child.CaptureGeneratedMetadata(parent)
	assert.Nil(t, child.Metadata.Project)
	assert.Equal(t, "original", *child.Metadata.Namespace)
}
