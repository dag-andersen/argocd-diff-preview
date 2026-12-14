package argoapplication

import (
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestFilterUnchangedGeneratedApps(t *testing.T) {
	for _, tc := range []struct {
		name                                                                                                      string
		watch, dependency, fallback, selective, external, chart, multiSource, standalone, duplicate, always, skip bool
		noFiles, identical                                                                                        bool
	}{
		{name: "generator only", watch: true, skip: true},
		{name: "watched change", watch: true, dependency: true},
		{name: "missing watch fallback", fallback: true},
		{name: "missing watch opted out", skip: true},
		{name: "selective redirects preserve pins", watch: true, selective: true},
		{name: "external revision changed", watch: true, external: true},
		{name: "chart version changed", watch: true, chart: true},
		{name: "multiple redirected sources", watch: true, multiSource: true, skip: true},
		{name: "multiple sources with a changed chart version", watch: true, multiSource: true, chart: true},
		{name: "standalone app", watch: true, standalone: true},
		{name: "duplicate generated name", watch: true, duplicate: true},
		{name: "always render", watch: true, always: true},
		{name: "no changed file list skips exact copies", noFiles: true, identical: true, fallback: true, skip: true},
		{name: "no changed file list preserves redirected revisions", noFiles: true},
		{name: "no changed file list preserves changed chart versions", noFiles: true, chart: true},
		{name: "no changed file list preserves ambiguous pairs", noFiles: true, identical: true, duplicate: true},
		{name: "no changed file list respects always render", noFiles: true, identical: true, always: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := mustNewTestSelector(t, "test/repo", "")
			makeApp := func(revision string) ArgoResource {
				app := createGeneratedApplicationForTest("alpha", "appset.yaml")
				app.AppSetGenerated = true
				source := map[string]any{"repoURL": "https://github.com/test/repo.git", "path": "manifests/alpha", "targetRevision": revision}
				if tc.external {
					source["repoURL"] = "https://github.com/test/external.git"
				}
				if tc.chart && !tc.multiSource {
					source["chart"] = "alpha"
				}
				if tc.multiSource {
					secondary := map[string]any{"repoURL": source["repoURL"], "ref": "values", "targetRevision": revision}
					if tc.chart {
						secondary = map[string]any{"repoURL": source["repoURL"], "chart": "alpha", "targetRevision": revision}
					}
					unstructured.RemoveNestedField(app.Yaml.Object, "spec", "source")
					require.NoError(t, unstructured.SetNestedSlice(app.Yaml.Object, []any{source, secondary}, "spec", "sources"))
				} else {
					require.NoError(t, unstructured.SetNestedMap(app.Yaml.Object, source, "spec", "source"))
				}
				annotations := map[string]string{}
				if tc.watch {
					annotations["argocd.argoproj.io/manifest-generate-paths"] = "/manifests/alpha"
				}
				if tc.always {
					annotations[AnnotationRender] = "always"
				}
				app.Yaml.SetAnnotations(annotations)
				return app
			}
			targetRevision := "target"
			if tc.identical {
				targetRevision = "base"
			}
			a, b := makeApp("base"), makeApp(targetRevision)
			originalBase, originalTarget := a.Yaml.DeepCopy(), b.Yaml.DeepCopy()
			b.AppSetGenerated = !tc.standalone
			base, target := &ArgoSelection{SelectedApps: []ArgoResource{a}}, &ArgoSelection{SelectedApps: []ArgoResource{b}}
			if tc.duplicate {
				other := b
				other.FileName = "other-appset.yaml"
				target.SelectedApps = append(target.SelectedApps, other)
			}
			options := ApplicationSelectionOptions{
				WatchIfNoWatchPatternFound: tc.fallback,
			}
			if !tc.noFiles {
				options.FilesChanged = []string{"appset.yaml"}
			}
			if tc.dependency {
				options.FilesChanged = append(options.FilesChanged, "manifests/alpha/configmap.yaml")
			}
			var redirects []string
			if tc.selective {
				redirects = []string{"main"}
			}
			FilterUnchangedGeneratedApps(base, target, *repo, redirects, options)
			if tc.skip {
				require.Empty(t, base.SelectedApps)
				require.Empty(t, target.SelectedApps)
				require.Equal(t, []ArgoResource{a}, base.SkippedApps)
				require.Equal(t, []ArgoResource{b}, target.SkippedApps)
			} else {
				require.NotEmpty(t, base.SelectedApps)
				require.NotEmpty(t, target.SelectedApps)
				require.Empty(t, base.SkippedApps)
				require.Empty(t, target.SkippedApps)
			}
			require.Equal(t, originalBase, a.Yaml)
			require.Equal(t, originalTarget, b.Yaml)
		})
	}
}
