package duplicates

import (
	"github.com/dag-andersen/argocd-diff-preview/pkg/argoapplication"
	"github.com/dag-andersen/argocd-diff-preview/pkg/repository"
	"github.com/rs/zerolog/log"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// GeneratedApplicationComparison describes the preview redirects and dependency
// filters used when comparing Applications after ApplicationSet generation.
type GeneratedApplicationComparison struct {
	BaseRevision     string
	TargetRevision   string
	RepoSelector     repository.Selector
	SelectionOptions argoapplication.ApplicationSelectionOptions
}

// RemoveIdenticalGeneratedApplications ignores preview revisions for generated
// pairs, but keeps Applications whose dependencies may have changed.
func RemoveIdenticalGeneratedApplications(baseApps, targetApps *argoapplication.ArgoSelection, comparison GeneratedApplicationComparison) (*argoapplication.ArgoSelection, *argoapplication.ArgoSelection) {
	return removeIdenticalCopiesBetweenBranches(baseApps, targetApps, &comparison)
}

func (c *GeneratedApplicationComparison) watchesChangedFiles(app argoapplication.ArgoResource) bool {
	selected, reason := app.WatchesChangedFiles(c.SelectionOptions.FilesChanged,
		c.SelectionOptions.IgnoreInvalidWatchPattern, c.SelectionOptions.WatchIfNoWatchPatternFound)
	if selected {
		log.Debug().Str("app", app.GetLongName()).Msgf("Keeping generated Application because: %s", reason)
	}
	return selected
}

func applicationsEqual(baseApp, targetApp argoapplication.ArgoResource, comparison *GeneratedApplicationComparison) bool {
	if comparison == nil || !baseApp.Generated || !targetApp.Generated {
		return yamlEqual(baseApp.Yaml, targetApp.Yaml)
	}
	return yamlEqual(comparison.applicationYAML(baseApp, comparison.BaseRevision),
		comparison.applicationYAML(targetApp, comparison.TargetRevision))
}

func (c *GeneratedApplicationComparison) applicationYAML(app argoapplication.ArgoResource, revision string) *unstructured.Unstructured {
	if app.Yaml == nil || revision == "" {
		return app.Yaml
	}
	copy := app.Yaml.DeepCopy()
	spec, _ := copy.Object["spec"].(map[string]any)
	if source, ok := spec["source"].(map[string]any); ok {
		c.normalizeSource(source, revision)
	}
	if sources, ok := spec["sources"].([]any); ok {
		for _, item := range sources {
			if source, ok := item.(map[string]any); ok {
				c.normalizeSource(source, revision)
			}
		}
	}
	return copy
}

func (c *GeneratedApplicationComparison) normalizeSource(source map[string]any, revision string) {
	if _, chart := source["chart"]; chart {
		return
	}
	repoURL, _ := source["repoURL"].(string)
	if repoURL != "" && c.RepoSelector.Matches(repoURL) && source["targetRevision"] == revision {
		source["targetRevision"] = "<preview-revision>"
	}
}
