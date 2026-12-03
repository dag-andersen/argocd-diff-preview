package argoapplication

import (
	"reflect"

	"github.com/rs/zerolog/log"
)

// Skip only unambiguous pairs of generated Applications with unchanged
// definitions and no watched changes. The parent filename is used to select
// the ApplicationSet for expansion, not as an implicit child dependency here.
func skipUnchangedGeneratedApps(base, target *ArgoSelection, options ApplicationSelectionOptions) {
	if len(options.FilesChanged) == 0 {
		return
	}
	indexApps := func(apps []ArgoResource) map[string]int {
		index := make(map[string]int, len(apps))
		for i, app := range apps {
			if _, exists := index[app.Name]; exists {
				index[app.Name] = -1
			} else {
				index[app.Name] = i
			}
		}
		return index
	}
	baseIndex, targetIndex := indexApps(base.SelectedApps), indexApps(target.SelectedApps)
	baseSkip, targetSkip := make(map[int]bool), make(map[int]bool)
	canSkip := func(app ArgoResource) bool {
		if app.generatedDefinition == nil || app.GetRenderMode() == RenderAlways {
			return false
		}
		watches, _ := app.watchesChangedFiles(options.FilesChanged, options.IgnoreInvalidWatchPattern, options.WatchIfNoWatchPatternFound)
		return !watches
	}
	for key, i := range baseIndex {
		j, found := targetIndex[key]
		if !found || i < 0 || j < 0 {
			continue
		}
		a, b := base.SelectedApps[i], target.SelectedApps[j]
		if a.FileName == b.FileName && a.generatedDefinition != nil && b.generatedDefinition != nil &&
			reflect.DeepEqual(a.generatedDefinition.Object, b.generatedDefinition.Object) && canSkip(a) && canSkip(b) {
			baseSkip[i], targetSkip[j] = true, true
		}
	}
	if len(baseSkip) == 0 {
		return
	}
	moveToSkipped := func(selection *ArgoSelection, skip map[int]bool) {
		var selected []ArgoResource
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
