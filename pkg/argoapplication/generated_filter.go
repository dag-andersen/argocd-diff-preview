package argoapplication

import (
	"reflect"

	"github.com/dag-andersen/argocd-diff-preview/pkg/repository"
	"github.com/rs/zerolog/log"
)

// FilterUnchangedGeneratedApps skips generated Application pairs that have
// equivalent definitions and no watched changes. The YAML used for rendering
// is never modified.
func FilterUnchangedGeneratedApps(base, target *ArgoSelection, repo repository.Selector, redirectRevisions []string, options ApplicationSelectionOptions) {
	if len(options.FilesChanged) == 0 {
		return
	}
	index := func(apps []ArgoResource) map[string]int {
		byName := make(map[string]int, len(apps))
		for i, app := range apps {
			if _, exists := byName[app.Name]; exists {
				byName[app.Name] = -1
			} else {
				byName[app.Name] = i
			}
		}
		return byName
	}
	baseIndex, targetIndex := index(base.SelectedApps), index(target.SelectedApps)
	baseSkip, targetSkip := make(map[int]bool), make(map[int]bool)
	watchesChanged := func(app ArgoResource) bool {
		// Its ApplicationSet file already triggered expansion. Here we only
		// check the generated Application's declared dependencies.
		watches, _ := app.watchesChangedFiles(options.FilesChanged, options.IgnoreInvalidWatchPattern, options.WatchIfNoWatchPatternFound)
		return watches
	}
	for name, i := range baseIndex {
		j, found := targetIndex[name]
		if !found || i < 0 || j < 0 {
			continue
		}
		a, b := base.SelectedApps[i], target.SelectedApps[j]
		if !a.AppSetGenerated || !b.AppSetGenerated || a.FileName != b.FileName || a.Yaml == nil || b.Yaml == nil ||
			a.GetRenderMode() == RenderAlways || b.GetRenderMode() == RenderAlways {
			continue
		}

		left, right := a.Yaml, b.Yaml
		// Do not infer redirect provenance when the user supplied a selective
		// redirect list. With the default policy, normalize same-repo sources
		// on copies using the exact source-redirection logic used by patching.
		if len(redirectRevisions) == 0 {
			leftCopy, rightCopy := a, b
			leftCopy.Yaml, rightCopy.Yaml = left.DeepCopy(), right.DeepCopy()
			const comparisonRevision = "<preview-revision>"
			if leftCopy.RedirectSources(&repo, comparisonRevision, nil) != nil ||
				rightCopy.RedirectSources(&repo, comparisonRevision, nil) != nil {
				continue
			}
			left, right = leftCopy.Yaml, rightCopy.Yaml
		}
		if reflect.DeepEqual(left.Object, right.Object) && !watchesChanged(a) && !watchesChanged(b) {
			baseSkip[i], targetSkip[j] = true, true
		}
	}
	if len(baseSkip) == 0 {
		return
	}
	moveToSkipped := func(selection *ArgoSelection, skip map[int]bool) {
		selected := make([]ArgoResource, 0, len(selection.SelectedApps)-len(skip))
		for i, app := range selection.SelectedApps {
			if skip[i] {
				selection.SkippedApps = append(selection.SkippedApps, app)
			} else {
				selected = append(selected, app)
			}
		}
		selection.SelectedApps = selected
	}
	moveToSkipped(base, baseSkip)
	moveToSkipped(target, targetSkip)
	log.Info().Msgf("🤖 Skipped %d unchanged generated Application pairs with no watched changes", len(baseSkip))
}
