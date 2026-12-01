package duplicates

import (
	"testing"

	"github.com/dag-andersen/argocd-diff-preview/pkg/argoapplication"
	"github.com/dag-andersen/argocd-diff-preview/pkg/git"
	"github.com/dag-andersen/argocd-diff-preview/pkg/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func generatedApplication(branch git.BranchType, revision string) argoapplication.ArgoResource {
	app := createTestArgoResourceWithAnnotations("Application", "api", "appset.yaml", branch,
		map[string]string{"argocd.argoproj.io/manifest-generate-paths": "/manifests/api"})
	app.Generated = true
	app.Yaml.Object["spec"].(map[string]any)["source"] = map[string]any{
		"repoURL": "https://github.com/example/apps.git", "path": "manifests/api", "targetRevision": revision,
	}
	return app
}

func TestRemoveIdenticalGeneratedApplications(t *testing.T) {
	type mutation func(*argoapplication.ArgoResource, *argoapplication.ArgoResource, *GeneratedApplicationComparison)
	source := func(app *argoapplication.ArgoResource) map[string]any {
		return app.Yaml.Object["spec"].(map[string]any)["source"].(map[string]any)
	}
	annotations := func(app *argoapplication.ArgoResource, values map[string]string) { app.Yaml.SetAnnotations(values) }
	cases := []struct {
		name   string
		change mutation
		keep   bool
	}{
		{name: "generator refactor with unchanged dependencies"},
		{name: "matching manifest path", keep: true, change: func(_, _ *argoapplication.ArgoResource, c *GeneratedApplicationComparison) {
			c.SelectionOptions.FilesChanged = []string{"appset.yaml", "manifests/api/configmap.yaml"}
		}},
		{name: "relative manifest path", keep: true, change: func(b, a *argoapplication.ArgoResource, c *GeneratedApplicationComparison) {
			for _, app := range []*argoapplication.ArgoResource{b, a} {
				annotations(app, map[string]string{"argocd.argoproj.io/manifest-generate-paths": "."})
			}
			c.SelectionOptions.FilesChanged = []string{"manifests/api/configmap.yaml"}
		}},
		{name: "matching watch regex", keep: true, change: func(b, a *argoapplication.ArgoResource, c *GeneratedApplicationComparison) {
			for _, app := range []*argoapplication.ArgoResource{b, a} {
				annotations(app, map[string]string{argoapplication.AnnotationWatchPattern: "^shared/"})
			}
			c.SelectionOptions.FilesChanged = []string{"shared/values.yaml"}
		}},
		{name: "nonmatching watch regex", change: func(b, a *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			for _, app := range []*argoapplication.ArgoResource{b, a} {
				annotations(app, map[string]string{argoapplication.AnnotationWatchPattern: "^shared/"})
			}
		}},
		{name: "dependency watched on target only", keep: true, change: func(_, a *argoapplication.ArgoResource, c *GeneratedApplicationComparison) {
			annotations(a, map[string]string{"argocd.argoproj.io/manifest-generate-paths": "/shared"})
			c.SelectionOptions.FilesChanged = []string{"shared/values.yaml"}
		}},
		{name: "always on both sides", keep: true, change: func(b, a *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			for _, app := range []*argoapplication.ArgoResource{b, a} {
				annotations(app, map[string]string{argoapplication.AnnotationRender: "always"})
			}
		}},
		{name: "always on base only", keep: true, change: func(b, _ *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			annotations(b, map[string]string{argoapplication.AnnotationRender: "always"})
		}},
		{name: "always on target only", keep: true, change: func(_, a *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			annotations(a, map[string]string{argoapplication.AnnotationRender: "always"})
		}},
		{name: "missing annotations with fallback", keep: true, change: func(b, a *argoapplication.ArgoResource, c *GeneratedApplicationComparison) {
			annotations(b, nil)
			annotations(a, nil)
			c.SelectionOptions.WatchIfNoWatchPatternFound = true
		}},
		{name: "missing annotations without fallback", change: func(b, a *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			annotations(b, nil)
			annotations(a, nil)
		}},
		{name: "no changed-file filter", keep: true, change: func(_, _ *argoapplication.ArgoResource, c *GeneratedApplicationComparison) {
			c.SelectionOptions.FilesChanged = nil
		}},
		{name: "changed source path", keep: true, change: func(_, a *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			source(a)["path"] = "manifests/other"
		}},
		{name: "changed helm values", keep: true, change: func(_, a *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			source(a)["helm"] = map[string]any{"values": "replicas: 2"}
		}},
		{name: "changed pinned revisions", keep: true, change: func(b, a *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			source(b)["targetRevision"] = "v1.0.0"
			source(a)["targetRevision"] = "v2.0.0"
		}},
		{name: "identical pinned revision", change: func(b, a *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			source(b)["targetRevision"] = "v1.0.0"
			source(a)["targetRevision"] = "v1.0.0"
		}},
		{name: "pinned to redirected revision", keep: true, change: func(b, _ *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			source(b)["targetRevision"] = "v1.0.0"
		}},
		{name: "external repo revisions", keep: true, change: func(b, a *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			source(b)["repoURL"] = "https://github.com/external/apps"
			source(a)["repoURL"] = "https://github.com/external/apps"
		}},
		{name: "chart revisions", keep: true, change: func(b, a *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			source(b)["chart"] = "api"
			source(a)["chart"] = "api"
		}},
		{name: "repo regex", change: func(_, _ *argoapplication.ArgoResource, c *GeneratedApplicationComparison) {
			selector, err := repository.NewSelector("", "github.com/example/apps")
			require.NoError(t, err)
			c.RepoSelector = *selector
		}},
		{name: "ordinary applications retain comparison behavior", keep: true, change: func(b, a *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			b.Generated = false
			a.Generated = false
		}},
		{name: "multiple redirected sources", change: func(b, a *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			for _, app := range []*argoapplication.ArgoResource{b, a} {
				primary := source(app)
				spec := app.Yaml.Object["spec"].(map[string]any)
				delete(spec, "source")
				spec["sources"] = []any{primary, map[string]any{
					"repoURL": "https://github.com/example/apps.git", "ref": "values", "targetRevision": primary["targetRevision"],
				}}
			}
		}},
		{name: "multiple sources with changed external revision", keep: true, change: func(b, a *argoapplication.ArgoResource, _ *GeneratedApplicationComparison) {
			for _, app := range []*argoapplication.ArgoResource{b, a} {
				primary := source(app)
				spec := app.Yaml.Object["spec"].(map[string]any)
				delete(spec, "source")
				spec["sources"] = []any{primary, map[string]any{
					"repoURL": "https://github.com/external/values.git", "ref": "values", "targetRevision": primary["targetRevision"],
				}}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			baseApp := generatedApplication(git.Base, "base-sha")
			targetApp := generatedApplication(git.Target, "target-sha")
			comparison := GeneratedApplicationComparison{
				BaseRevision: "base-sha", TargetRevision: "target-sha", RepoSelector: repository.Selector{Repo: "example/apps"},
				SelectionOptions: argoapplication.ApplicationSelectionOptions{FilesChanged: []string{"appset.yaml"}},
			}
			if tc.change != nil {
				tc.change(&baseApp, &targetApp, &comparison)
			}
			originalBase, originalTarget := baseApp.Yaml.DeepCopy(), targetApp.Yaml.DeepCopy()
			base, target := RemoveIdenticalGeneratedApplications(createArgoSelection([]argoapplication.ArgoResource{baseApp}),
				createArgoSelection([]argoapplication.ArgoResource{targetApp}), comparison)
			selected, skipped := 0, 1
			if tc.keep {
				selected, skipped = 1, 0
			}
			assert.Len(t, base.SelectedApps, selected)
			assert.Len(t, target.SelectedApps, selected)
			assert.Len(t, base.SkippedApps, skipped)
			assert.Len(t, target.SkippedApps, skipped)
			assert.Equal(t, originalBase, baseApp.Yaml, "comparison must not modify rendering YAML")
			assert.Equal(t, originalTarget, targetApp.Yaml, "comparison must not modify rendering YAML")
		})
	}
}

func TestRemoveIdenticalGeneratedApplicationsPreservesAddedAndDeletedApps(t *testing.T) {
	baseApp, targetApp := generatedApplication(git.Base, "base-sha"), generatedApplication(git.Target, "target-sha")
	deleted, added := generatedApplication(git.Base, "base-sha"), generatedApplication(git.Target, "target-sha")
	deleted.Id, deleted.Name = "deleted", "deleted"
	deleted.Yaml.SetName("deleted")
	added.Id, added.Name = "added", "added"
	added.Yaml.SetName("added")
	base, target := RemoveIdenticalGeneratedApplications(createArgoSelection([]argoapplication.ArgoResource{baseApp, deleted}),
		createArgoSelection([]argoapplication.ArgoResource{targetApp, added}), GeneratedApplicationComparison{
			BaseRevision: "base-sha", TargetRevision: "target-sha", RepoSelector: repository.Selector{Repo: "example/apps"},
			SelectionOptions: argoapplication.ApplicationSelectionOptions{FilesChanged: []string{"appset.yaml"}},
		})
	require.Len(t, base.SelectedApps, 1)
	require.Len(t, target.SelectedApps, 1)
	assert.Equal(t, "deleted", base.SelectedApps[0].Name)
	assert.Equal(t, "added", target.SelectedApps[0].Name)
}
