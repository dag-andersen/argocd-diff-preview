package argoapplication

import (
	"testing"

	"github.com/dag-andersen/argocd-diff-preview/pkg/git"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestAppSetGenerationManifestPreservesOriginalWorkloadRevision(t *testing.T) {
	appSet := createGeneratedAppSetForTest("apps", "appset.yaml")
	const repo = "https://github.com/test/repo.git"
	require.NoError(t, unstructured.SetNestedMap(appSet.Yaml.Object, map[string]any{
		"repoURL": repo, "targetRevision": "main", "path": "manifests",
	}, "spec", "template", "spec", "source"))
	require.NoError(t, unstructured.SetNestedSlice(appSet.Yaml.Object, []any{
		map[string]any{"git": map[string]any{"repoURL": repo, "revision": "main"}},
	}, "spec", "generators"))
	selector := mustNewTestSelector(t, "test/repo", "")
	patched, err := patchApplications("argocd", []ArgoResource{appSet}, git.NewBranch("feature", git.Target), *selector, nil)
	require.NoError(t, err)
	generation, err := appSetGenerationManifest(patched[0])
	require.NoError(t, err)
	path := []string{"spec", "template", "spec", "source", "targetRevision"}
	revision, _, _ := unstructured.NestedString(generation.Object, path...)
	require.Equal(t, "main", revision)
	revision, _, _ = unstructured.NestedString(patched[0].Yaml.Object, path...)
	require.Equal(t, "feature", revision)
	generators, _, _ := unstructured.NestedSlice(generation.Object, "spec", "generators")
	revision, _, _ = unstructured.NestedString(generators[0].(map[string]any), "git", "revision")
	require.Equal(t, "feature", revision)

	require.NoError(t, unstructured.SetNestedField(patched[0].Yaml.Object, "spec: {}", "spec", "templatePatch"))
	generation, err = appSetGenerationManifest(patched[0])
	require.NoError(t, err)
	require.Same(t, patched[0].Yaml, generation)
}

func TestSkipUnchangedGeneratedApps(t *testing.T) {
	for _, tc := range []struct {
		name, watch, targetRevision, render string
		changed                             []string
		duplicate, plain, watchByDefault    bool
		skip                                bool
	}{
		{name: "generator only", watch: "/manifests/alpha", changed: []string{"appset.yaml"}, skip: true},
		{name: "watched dependency", watch: "/manifests/alpha", changed: []string{"appset.yaml", "manifests/alpha/configmap.yaml"}},
		{name: "explicit revision changed", watch: "/manifests/alpha", targetRevision: "target", changed: []string{"appset.yaml"}},
		{name: "always render", watch: "/manifests/alpha", render: "always", changed: []string{"appset.yaml"}},
		{name: "no watch default", watchByDefault: true, changed: []string{"appset.yaml"}},
		{name: "no watch opted out", changed: []string{"appset.yaml"}, skip: true},
		{name: "no changed file list", watch: "/manifests/alpha"},
		{name: "ambiguous name", watch: "/manifests/alpha", changed: []string{"appset.yaml"}, duplicate: true},
		{name: "standalone target", watch: "/manifests/alpha", changed: []string{"appset.yaml"}, plain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := createGeneratedApplicationForTest("alpha", "appset.yaml")
			annotations := map[string]string{}
			if tc.watch != "" {
				annotations["argocd.argoproj.io/manifest-generate-paths"] = tc.watch
			}
			if tc.render != "" {
				annotations[AnnotationRender] = tc.render
			}
			app.Yaml.SetAnnotations(annotations)
			require.NoError(t, unstructured.SetNestedField(app.Yaml.Object, "base", "spec", "source", "targetRevision"))
			app.generatedDefinition = app.Yaml.DeepCopy()
			other := app
			other.Yaml = app.Yaml.DeepCopy()
			require.NoError(t, unstructured.SetNestedField(other.Yaml.Object, "target", "spec", "source", "targetRevision"))
			if tc.targetRevision != "" {
				other.generatedDefinition = other.Yaml.DeepCopy()
			}
			if tc.plain {
				other.generatedDefinition = nil
			}
			base := &ArgoSelection{SelectedApps: []ArgoResource{app}}
			target := &ArgoSelection{SelectedApps: []ArgoResource{other}}
			if tc.duplicate {
				duplicate := other
				duplicate.FileName = "other.yaml"
				target.SelectedApps = append(target.SelectedApps, duplicate)
			}
			skipUnchangedGeneratedApps(base, target, ApplicationSelectionOptions{
				FilesChanged: tc.changed, WatchIfNoWatchPatternFound: tc.watchByDefault,
			})
			if tc.skip {
				require.Empty(t, base.SelectedApps)
				require.Empty(t, target.SelectedApps)
				require.Equal(t, []ArgoResource{app}, base.SkippedApps)
				require.Equal(t, []ArgoResource{other}, target.SkippedApps)
			} else {
				require.Len(t, base.SelectedApps, 1)
				require.NotEmpty(t, target.SelectedApps)
				require.Empty(t, base.SkippedApps)
				require.Empty(t, target.SkippedApps)
			}
		})
	}
}
