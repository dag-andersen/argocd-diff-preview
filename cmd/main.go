package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dag-andersen/argocd-diff-preview/pkg/argoapplication"
	"github.com/dag-andersen/argocd-diff-preview/pkg/argocd"
	"github.com/dag-andersen/argocd-diff-preview/pkg/diff"
	"github.com/dag-andersen/argocd-diff-preview/pkg/duplicates"
	"github.com/dag-andersen/argocd-diff-preview/pkg/extract"
	"github.com/dag-andersen/argocd-diff-preview/pkg/fileparsing"
	"github.com/dag-andersen/argocd-diff-preview/pkg/git"
	"github.com/dag-andersen/argocd-diff-preview/pkg/k8s"
	"github.com/dag-andersen/argocd-diff-preview/pkg/reposerverextract"
	"github.com/dag-andersen/argocd-diff-preview/pkg/resource_filter"
	"github.com/dag-andersen/argocd-diff-preview/pkg/utils"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

func main() {
	startTime := time.Now()

	cfg := Parse()
	if cfg == nil {
		return
	}

	defer func() {
		duration := time.Since(startTime)
		log.Info().Msgf("✨ Total execution time: %s", duration.Round(time.Second))
	}()

	if err := run(cfg); err != nil {
		log.Error().Msgf("❌ %v", err)
		helpMessage := extract.GetHelpMessage(err)
		if helpMessage != "" {
			log.Info().Msgf("💡 Help: %s", helpMessage)
		}
		if !cfg.Debug {
			log.Info().Msg("🕵️ Run with '--debug' for more details")
		} else {
			log.Info().Msg("🐛 If you believe this error is caused by a bug, please open an issue on GitHub")
		}
		os.Exit(1)
	}
}

func run(cfg *Config) error {
	startTime := time.Now()

	// Get values directly from the config - no getters needed
	fileRegex := cfg.FileRegex
	selectors := cfg.Selectors
	filesChanged := cfg.FilesChanged
	redirectRevisions := cfg.RedirectRevisions
	clusterProvider := cfg.ClusterProvider

	// Create unique ID only consisting of lowercase letters of 5 characters
	uniqueID := uuid.New().String()[:5]

	if !cfg.CreateCluster && !cfg.DryRun {
		log.Info().Msgf("🔑 Unique ID for this run: %s", uniqueID)
	}

	// Create branches
	baseBranch := git.NewBranch(cfg.BaseBranch, git.Base)
	targetBranch := git.NewBranch(cfg.TargetBranch, git.Target)

	if cfg.AutoDetectFilesChanged && len(filesChanged) == 0 {
		log.Info().Msg("🔍 Auto-detecting changed files")
		cf, duration, err := fileparsing.ListChangedFiles(baseBranch.FolderName(), targetBranch.FolderName())
		if err != nil {
			log.Error().Msgf("❌ Failed to auto-detect changed files: %s", err)
			return err
		}
		log.Info().Msgf("🔍 Found %d changed files in %s", len(cf), duration.Round(time.Second))
		filesChanged = cf
	}

	// Check if users limited the Application Selection
	searchIsLimited := len(selectors) > 0 || len(filesChanged) > 0 || fileRegex != nil

	appSelectionOptions := argoapplication.ApplicationSelectionOptions{
		Selector:                   selectors,
		FileRegex:                  fileRegex,
		FilesChanged:               filesChanged,
		IgnoreInvalidWatchPattern:  cfg.IgnoreInvalidWatchPattern,
		WatchIfNoWatchPatternFound: cfg.WatchIfNoWatchPatternFound,
		CaptureMetadata:            cfg.OutputAppMetadata,
	}

	// Get applications for both branches
	baseApps, targetApps, err := argoapplication.GetApplicationsForBranches(
		cfg.ArgocdNamespace,
		baseBranch,
		targetBranch,
		appSelectionOptions,
		cfg.RepoSelector,
		redirectRevisions,
	)
	if err != nil {
		log.Error().Msgf("❌ Failed to get applications")
		return err
	}

	baseApps, targetApps = duplicates.RemoveIdenticalCopiesBetweenBranches(baseApps, targetApps)

	// If dry-run is enabled, show which applications would be processed and exit
	if cfg.DryRun {
		log.Info().Msg("💨 This is a dry run. The following application[sets] would be processed:")
		if len(baseApps.SelectedApps) > 0 {
			log.Info().Msgf("👇 Base Branch ('%s'):", baseBranch.Name)
			for _, app := range baseApps.SelectedApps {
				log.Info().Msgf("  - %s: %s (%s)", app.Kind.ShortName(), app.Name, app.FileName)
			}
		} else {
			log.Info().Msgf("🤷 No applications selected for the base branch ('%s').", baseBranch.Name)
		}

		if len(targetApps.SelectedApps) > 0 {
			log.Info().Msgf("👇 Target Branch ('%s'):", targetBranch.Name)
			for _, app := range targetApps.SelectedApps {
				log.Info().Msgf("  - %s: %s (%s)", app.Kind.ShortName(), app.Name, app.FileName)
			}
		} else {
			log.Info().Msgf("🤷 No applications selected for the target branch ('%s').", targetBranch.Name)
		}

		log.Info().Msg("✅ Dry run complete. No cluster was created and no diff was generated.")
		return nil
	}

	// Return if no applications are found
	foundBaseApps := len(baseApps.SelectedApps) > 0
	foundTargetApps := len(targetApps.SelectedApps) > 0
	if !foundBaseApps && !foundTargetApps {
		log.Info().Msg("👀 Found no applications to process in either branch")

		// Write a message to the output file when no applications are found
		if err := utils.CreateFolder(cfg.OutputFolder, true); err != nil {
			log.Error().Msgf("❌ Failed to create output folder: %s", cfg.OutputFolder)
			return err
		}

		if err := diff.WriteNoAppsFoundMessage(cfg.Title, cfg.OutputFolder, selectors, filesChanged, cfg.WatchIfNoWatchPatternFound); err != nil {
			log.Error().Msgf("❌ Failed to write no apps found message")
			return err
		}

		return writeApplicationMetadata(cfg, baseBranch, targetBranch, baseApps, targetApps, nil, nil)
	}

	var clusterCreationDuration time.Duration
	if cfg.CreateCluster {
		// Create cluster and install Argo CD
		duration, err := clusterProvider.CreateCluster()
		if err != nil {
			log.Error().Msgf("❌ Failed to create cluster")
			return err
		}
		clusterCreationDuration = duration
	}

	defer func() {
		if cfg.CreateCluster {
			if !cfg.KeepClusterAlive {
				clusterProvider.DeleteCluster(true)
			} else {
				log.Info().Msg("🧟 Cluster will be kept alive after the tool finishes")
			}
		}
	}()

	// create k8s client
	k8sClient, err := k8s.NewClient(cfg.DisableClientThrottling)
	if err != nil {
		log.Error().Err(err).Msgf("❌ Failed to create k8s client")
		return err
	}

	// Delete old applications
	if !cfg.CreateCluster {
		ageInMinutes := 20
		if err := k8sClient.DeleteAllApplicationsOlderThan(cfg.ArgocdNamespace, ageInMinutes); err != nil {
			log.Error().Msgf("❌ Failed to delete old applications")
			return err
		}
	}

	tempFolder := "temp"
	if err := utils.CreateFolder(tempFolder, true); err != nil {
		log.Error().Msgf("❌ Failed to clear temp folder: ./%s", tempFolder)
		return err
	}

	argocd := argocd.New(
		k8sClient,
		cfg.ArgocdNamespace,
		cfg.ArgocdChartVersion,
		cfg.ArgocdChartName,
		cfg.ArgocdChartURL,
		cfg.ArgocdChartRepoUsername,
		cfg.ArgocdChartRepoPassword,
		cfg.ArgocdLoginOptions,
		cfg.RenderMethod,
		cfg.ArgocdAuthToken,
		cfg.ArgocdConfigPath,
		cfg.RepoServerAddress,
	)

	// Ensure cleanup is performed when we exit (e.g., stopping port forwards)
	defer argocd.Cleanup()

	var argocdInstallationDuration time.Duration
	if cfg.CreateCluster {
		// Install Argo CD
		duration, err := argocd.Install(cfg.Debug, cfg.PreinstallFolder, cfg.SecretsFolder)
		if err != nil {
			log.Error().Msgf("❌ Failed to install Argo CD")
			return err
		}
		argocdInstallationDuration = duration
	} else {
		duration, err := argocd.OnlyLogin()
		if err != nil {
			log.Error().Msgf("❌ Failed to login to Argo CD")
			return err
		}
		argocdInstallationDuration = duration
	}

	// Start background crash watcher for ArgoCD pods
	stopCrashWatcher := k8sClient.WatchForContainerRestarts(
		cfg.ArgocdNamespace,
		"app.kubernetes.io/part-of=argocd",
		5*time.Second,
	)
	defer close(stopCrashWatcher)

	// Generate applications from ApplicationSets
	baseApps, targetApps, convertAppSetsToAppsDuration, err := argoapplication.ConvertAppSetsToAppsInBothBranches(
		argocd,
		baseApps,
		targetApps,
		baseBranch,
		targetBranch,
		cfg.RepoSelector,
		tempFolder,
		redirectRevisions,
		cfg.Debug,
		cfg.FailOnDuplicateGeneratedApplications,
		appSelectionOptions,
	)
	if err != nil {
		log.Error().Msgf("❌ Failed to generate apps from ApplicationSets")
		return err
	}

	// Check for duplicates again
	baseApps, targetApps = duplicates.RemoveIdenticalCopiesBetweenBranches(baseApps, targetApps)

	// Return if no applications are found
	foundBaseApps = len(baseApps.SelectedApps) > 0
	foundTargetApps = len(targetApps.SelectedApps) > 0
	if !foundBaseApps && !foundTargetApps {
		log.Info().Msg("👀 Found no applications to render")

		// Write a message to the output file when no applications are found
		if err := utils.CreateFolder(cfg.OutputFolder, true); err != nil {
			log.Error().Msgf("❌ Failed to create output folder: %s", cfg.OutputFolder)
			return err
		}

		if err := diff.WriteNoAppsFoundMessage(cfg.Title, cfg.OutputFolder, selectors, filesChanged, cfg.WatchIfNoWatchPatternFound); err != nil {
			log.Error().Msgf("❌ Failed to write no apps found message")
			return err
		}

		return writeApplicationMetadata(cfg, baseBranch, targetBranch, baseApps, targetApps, nil, nil)
	}

	// enure unique ids
	baseApps.SelectedApps = argoapplication.UniqueIds(baseApps.SelectedApps, baseBranch)
	targetApps.SelectedApps = argoapplication.UniqueIds(targetApps.SelectedApps, targetBranch)

	if err := utils.CreateFolder(cfg.OutputFolder, true); err != nil {
		log.Error().Msgf("❌ Failed to create output folder: %s", cfg.OutputFolder)
		return err
	}

	// Advice the user to limit the Application Selection
	if !searchIsLimited && (len(baseApps.SelectedApps) > 50 || len(targetApps.SelectedApps) > 50) {
		log.Warn().Msgf("💡 You are rendering %d Applications. You might want to limit the Application rendered on each run.", len(baseApps.SelectedApps)+len(targetApps.SelectedApps))
		log.Warn().Msg("💡 Check out the documentation under section `Application Selection` for more information.")
	}

	// For debugging purposes, we can still write the manifests to files
	if cfg.Debug {
		// Generate application manifests as strings
		baseManifest := argoapplication.ApplicationsToString(baseApps.SelectedApps)
		targetManifest := argoapplication.ApplicationsToString(targetApps.SelectedApps)
		if err := utils.WriteFile(fmt.Sprintf("%s/%s.yaml", tempFolder, baseBranch.FolderName()), baseManifest); err != nil {
			log.Error().Msg("❌ Failed to write base apps")
			return err
		}
		if err := utils.WriteFile(fmt.Sprintf("%s/%s.yaml", tempFolder, targetBranch.FolderName()), targetManifest); err != nil {
			log.Error().Msg("❌ Failed to write target apps")
			return err
		}
	}

	// Store info about how many aps were skipped
	selectionInfo := diff.ConvertArgoSelectionToSelectionInfo(baseApps, targetApps)

	var baseManifests, targetManifests []extract.ExtractedApp
	var extractDuration time.Duration

	if cfg.RenderMethod == RenderMethodRepoServerAPI {

		// Extract resources by streaming source files directly to the Argo CD repo server via gRPC.
		// This bypasses the cluster reconciliation loop used by extract.RenderApplicationsFromBothBranches.
		if cfg.TraverseAppOfApps {
			baseManifests, targetManifests, extractDuration, err = reposerverextract.RenderApplicationsFromBothBranchesWithAppOfApps(
				argocd,
				baseBranch,
				targetBranch,
				cfg.Timeout,
				cfg.Concurrency,
				baseApps.SelectedApps,
				targetApps.SelectedApps,
				cfg.RepoSelector,
				appSelectionOptions,
				tempFolder,
				redirectRevisions,
			)
		} else {
			baseManifests, targetManifests, extractDuration, err = reposerverextract.RenderApplicationsFromBothBranches(
				argocd,
				baseBranch,
				targetBranch,
				cfg.Timeout,
				cfg.Concurrency,
				baseApps.SelectedApps,
				targetApps.SelectedApps,
				cfg.RepoSelector,
			)
		}
	} else {
		// Extract resources from the cluster based on each branch, passing the manifests directly
		deleteAfterProcessing := !cfg.CreateCluster
		baseManifests, targetManifests, extractDuration, err = extract.RenderApplicationsFromBothBranches(
			argocd,
			cfg.Timeout,
			cfg.Concurrency,
			baseApps.SelectedApps,
			targetApps.SelectedApps,
			uniqueID,
			deleteAfterProcessing,
		)
	}
	if err != nil {
		log.Error().Msg("❌ Failed to extract resources")
		return err
	}

	if !cfg.IncludeHelmHooks {
		baseManifests = extract.RemoveHelmHooks(baseManifests)
		targetManifests = extract.RemoveHelmHooks(targetManifests)
	}

	// Create info box for storing run time information
	statsInfo := diff.StatsInfo{
		FullDuration:               time.Since(startTime),
		ExtractDuration:            extractDuration + convertAppSetsToAppsDuration,
		ArgoCDInstallationDuration: argocdInstallationDuration,
		ClusterCreationDuration:    clusterCreationDuration,
		ApplicationCount:           len(baseManifests) + len(targetManifests),
	}

	// Write manifest files if requested
	if cfg.OutputAppManifests || cfg.OutputBranchManifests {
		writeStart := time.Now()
		if err := writeManifests(cfg.OutputFolder, baseBranch, baseManifests, cfg.IgnoreResourceRules, cfg.OutputAppManifests, cfg.OutputBranchManifests); err != nil {
			return err
		}
		if err := writeManifests(cfg.OutputFolder, targetBranch, targetManifests, cfg.IgnoreResourceRules, cfg.OutputAppManifests, cfg.OutputBranchManifests); err != nil {
			return err
		}
		log.Info().Msgf("💾 Writing manifests to '%s' took %s", cfg.OutputFolder, time.Since(writeStart).Round(time.Millisecond))
	}

	// Generate diff
	previewDuration, err := diff.GeneratePreview(
		cfg.Title,
		cfg.OutputFolder,
		baseBranch,
		targetBranch,
		baseManifests,
		targetManifests,
		&cfg.DiffIgnore,
		cfg.LineCount,
		cfg.MaxDiffLength,
		cfg.HideDeletedAppDiff,
		statsInfo,
		selectionInfo,
		cfg.ArgocdUIURL,
		cfg.IgnoreResourceRules,
	)
	if err != nil {
		log.Error().Msg("❌ Failed to generate diff")
		return err
	}
	if err := writeApplicationMetadata(cfg, baseBranch, targetBranch, baseApps, targetApps, baseManifests, targetManifests); err != nil {
		return err
	}

	// if preview took more than 5 seconds, log the duration
	if previewDuration > 5*time.Second {
		log.Info().Msgf("🔮 Diff generation took %s", previewDuration.Round(time.Millisecond))
	} else {
		log.Debug().Msgf("Diff generation took %s", previewDuration.Round(time.Millisecond))
	}

	log.Info().Msgf("⏰ Run time stats: %s", statsInfo.Stats())

	return nil
}

// writeManifests flattens apps once and writes manifest files based on the enabled options.
// If perApp is true, each app is written to its own file under <outputFolder>/<branchType>/.
// If perBranch is true, all apps are concatenated into <outputFolder>/<branchType>-branch.yaml.
func writeManifests(
	outputFolder string,
	branch *git.Branch,
	apps []extract.ExtractedApp,
	ignoreResourceRules []resource_filter.IgnoreResourceRule,
	perApp bool,
	perBranch bool,
) error {
	perAppFolder := fmt.Sprintf("%s/%s", outputFolder, branch.Type())
	if perApp {
		if err := utils.CreateFolder(perAppFolder, true); err != nil {
			return fmt.Errorf("failed to create folder: %s: %w", perAppFolder, err)
		}
	}

	var branchManifests []string

	for _, app := range apps {
		content, err := app.FlattenToString(ignoreResourceRules)
		if err != nil {
			return fmt.Errorf("failed to flatten app %s: %w", app.Name, err)
		}

		if perApp {
			// Always write the file, even if content is empty, so the user can see that
			// an application existed but had no rendered output.
			filePath := fmt.Sprintf("%s/%s.yaml", perAppFolder, app.Id)
			if err := utils.WriteFile(filePath, content); err != nil {
				return fmt.Errorf("failed to write manifest for app %s: %w", app.Name, err)
			}
		}

		if perBranch && content != "" {
			branchManifests = append(branchManifests, content)
		}
	}

	if perApp {
		log.Debug().Msgf("Wrote %d per-app manifest files to %s", len(apps), perAppFolder)
	}

	if perBranch {
		branchFilePath := fmt.Sprintf("%s/%s-branch.yaml", outputFolder, branch.Type())
		combined := strings.Join(branchManifests, "---\n")
		if err := utils.WriteFile(branchFilePath, combined); err != nil {
			return fmt.Errorf("failed to write branch manifests to %s: %w", branchFilePath, err)
		}
		log.Debug().Msgf("Wrote %d app manifests to %s", len(branchManifests), branchFilePath)
	}

	return nil
}
