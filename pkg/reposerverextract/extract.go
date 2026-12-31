// Package reposerverextract provides an alternative to pkg/extract that renders
// Argo CD Application manifests by streaming local source files directly to the
// Argo CD repo server via gRPC, instead of deploying Applications to the cluster
// and polling until they are reconciled.
//
// This approach is faster and simpler: no cluster-side Application objects are
// created, there is no reconciliation loop to wait for, and manifests are
// returned synchronously.
//
// The entry point is RenderApplicationsFromBothBranches, which has the same
// return type as extract.RenderApplicationsFromBothBranches so callers can
// switch between the two with minimal code changes.
package reposerverextract

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/argoproj/argo-cd/v3/common"
	"github.com/argoproj/argo-cd/v3/controller"
	"github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	repoapiclient "github.com/argoproj/argo-cd/v3/reposerver/apiclient"
	"github.com/rs/zerolog/log"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/dag-andersen/argocd-diff-preview/pkg/argoapplication"
	argocdPkg "github.com/dag-andersen/argocd-diff-preview/pkg/argocd"
	"github.com/dag-andersen/argocd-diff-preview/pkg/extract"
	"github.com/dag-andersen/argocd-diff-preview/pkg/git"
	"github.com/dag-andersen/argocd-diff-preview/pkg/reposerver"
	"github.com/dag-andersen/argocd-diff-preview/pkg/repository"
)

// resourceInfoProvider implements kubeutil.ResourceInfoProvider to supply
// namespace-scope information for Kubernetes resources.
type resourceInfoProvider struct {
	clusterScopedByGk map[schema.GroupKind]bool
}

func (p *resourceInfoProvider) IsNamespaced(gk schema.GroupKind) (bool, error) {
	_, isClusterScoped := p.clusterScopedByGk[gk]
	return !isClusterScoped, nil
}

// RenderApplicationsFromBothBranches renders manifests for all supplied base
// and target Applications by streaming their local source directories to the
// Argo CD repo server via gRPC.
//
// baseBranch / targetBranch identify the local folders that hold each branch's
// checked-out source files (e.g. "base-branch/" or "target-branch/").
//
// prRepo is the URL of the pull-request repository (e.g.
// "https://github.com/org/repo.git"). Sources whose repoURL does not match
// this URL point at a different repository whose files are not checked out
// locally; those sources are rendered via the remote GenerateManifest RPC so
// the repo server fetches them itself.
//
// The return type is identical to extract.RenderApplicationsFromBothBranches
// so that callers can swap implementations with minimal changes.
func RenderApplicationsFromBothBranches(
	argocd *argocdPkg.ArgoCDInstallation,
	baseBranch *git.Branch,
	targetBranch *git.Branch,
	timeout uint64,
	maxConcurrency uint,
	baseApps []argoapplication.ArgoResource,
	targetApps []argoapplication.ArgoResource,
	repoSelector repository.Selector,
) ([]extract.ExtractedApp, []extract.ExtractedApp, time.Duration, error) {
	startTime := time.Now()

	branchByType := map[git.BranchType]*git.Branch{
		git.Base:   baseBranch,
		git.Target: targetBranch,
	}

	log.Info().Msgf("📌 Final number of Applications planned to be rendered via repo server: [Base: %d], [Target: %d]",
		len(baseApps), len(targetApps))

	if err := extract.VerifyNoApplicationSets(baseApps); err != nil {
		return nil, nil, time.Since(startTime), err
	}

	if err := extract.VerifyNoApplicationSets(targetApps); err != nil {
		return nil, nil, time.Since(startTime), err
	}

	clusterScopedResources, apiVersions, err := argocd.K8sClient.GetClusterScopedResourcesAndAPIVersions()
	if err != nil {
		return nil, nil, time.Since(startTime), fmt.Errorf("failed to initialize render context: %w", err)
	}

	kubeVersion, err := argocd.K8sClient.GetServerVersion()
	if err != nil {
		return nil, nil, time.Since(startTime), fmt.Errorf("failed to get server version: %w", err)
	}

	// Mirror Argo CD's API server: pass the global kustomize build options from argocd-cm on every request;
	// the repo server never reads the ConfigMap. Missing ConfigMap access must not prevent rendering,
	// but applications that depend on global Kustomize options may then fail to render.
	kustomizeBuildOptions, err := argocd.K8sClient.GetConfigMapValue(argocd.Namespace, "argocd-cm", "kustomize.buildOptions")
	if err != nil {
		log.Warn().Err(err).Msg("⚠️ Unable to read kustomize.buildOptions from argocd-cm. Continuing without global Kustomize options; applications that depend on them may fail to render.")
		kustomizeBuildOptions = ""
	} else if kustomizeBuildOptions != "" {
		log.Info().Msgf("🔧 Using kustomize build options from argocd-cm: %s", kustomizeBuildOptions)
	}

	// Collect all unique repository URLs referenced by the Applications so that
	// FetchRepoCreds can enrich them with credentials from repo-creds templates.
	appRepoURLs := collectRepoURLs(baseApps, targetApps)

	// Fetch all repository credentials from the cluster once, upfront.
	// The repo server has no access to Kubernetes secrets - credentials must be
	// provided by the caller in every ManifestRequest. We mirror what the
	// ArgoCD app controller does in controller/state.go before calling the repo server.
	creds, err := FetchRepoCredsWithTimeout(context.Background(), repoCredsFetchTimeout, argocd.K8sClient, argocd.Namespace, appRepoURLs)
	if err != nil {
		return nil, nil, time.Since(startTime), fmt.Errorf("failed to fetch repository credentials: %w", err)
	}

	// Create a single repo server client shared across all goroutines.
	// EnsurePortForward is idempotent and mutex-protected inside the client.
	var repoClient *reposerver.Client
	if argocd.RepoServerAddress != "" {
		log.Info().Msgf("🔌 Connecting directly to Argo CD repo server at %s", argocd.RepoServerAddress)
		repoClient = reposerver.NewClientWithAddress(argocd.RepoServerAddress, false, true)
	} else {
		repoClient = reposerver.NewClient(argocd.K8sClient, argocd.Namespace)
		if err := repoClient.EnsurePortForward(); err != nil {
			return nil, nil, time.Since(startTime), fmt.Errorf("failed to set up port forward to repo server: %w", err)
		}
	}
	defer repoClient.Cleanup()

	allApps := append(baseApps, targetApps...)

	log.Info().Msgf("🤖 Rendering Applications via repo server (timeout in %d seconds)", timeout)

	// ── Worker pool ──────────────────────────────────────────────────────────

	type result struct {
		app extract.ExtractedApp
		err error
	}

	results := make(chan result, len(allApps))

	semSize := int(maxConcurrency)
	if semSize == 0 {
		semSize = len(allApps)
	}
	if semSize == 0 {
		semSize = 1
	}
	sem := make(chan struct{}, semSize)

	totalApps := len(allApps)
	var renderedApps atomic.Int32

	progressDone := make(chan bool)
	remainingTime := func() int {
		return max(0, int(timeout)-int(time.Since(startTime).Seconds()))
	}

	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				log.Info().Msgf("🤖 Rendered %d out of %d applications via repo server (timeout in %d seconds)",
					renderedApps.Load(), totalApps, remainingTime())
			case <-progressDone:
				return
			}
		}
	}()

	for _, app := range allApps {
		sem <- struct{}{}
		go func(app argoapplication.ArgoResource) {
			defer func() { <-sem }()

			if remainingTime() <= 0 {
				results <- result{err: fmt.Errorf("timeout reached before starting to render application: %s", app.GetLongName())}
				return
			}

			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(remainingTime())*time.Second)
			defer cancel()

			manifests, err := renderApp(ctx, repoClient, app, branchByType, clusterScopedResources, creds, &repoSelector, kubeVersion, apiVersions, kustomizeBuildOptions, helmChartPuller{})
			if err != nil {
				results <- result{err: fmt.Errorf("failed to render app %s: %w", app.GetLongName(), err)}
				return
			}

			renderedApps.Add(1)
			results <- result{app: extract.CreateExtractedApp(app.Id, app.Name, app.FileName, manifests, app.Branch)}
		}(app)
	}

	// ── Collect results ──────────────────────────────────────────────────────

	extractedBaseApps := make([]extract.ExtractedApp, 0, len(baseApps))
	extractedTargetApps := make([]extract.ExtractedApp, 0, len(targetApps))
	var firstError error

	for range len(allApps) {
		r := <-results
		if r.err != nil {
			if firstError == nil {
				firstError = r.err
			}
			log.Error().Err(r.err).Msg("❌ Failed to render application via repo server:")
			continue
		}
		switch r.app.Branch {
		case git.Base:
			extractedBaseApps = append(extractedBaseApps, r.app)
		case git.Target:
			extractedTargetApps = append(extractedTargetApps, r.app)
		default:
			if firstError == nil {
				firstError = fmt.Errorf("unknown branch type: '%s'", r.app.Branch)
			}
		}
	}

	close(progressDone)

	if firstError != nil {
		return nil, nil, time.Since(startTime), firstError
	}

	duration := time.Since(startTime)
	log.Info().Msgf("🎉 Rendered all %d applications via repo server in %s",
		renderedApps.Load(), duration.Round(time.Second))
	log.Info().Msgf("🤖 Got %d resources from %s-branch and %d from %s-branch via repo server",
		len(extractedBaseApps), git.Base, len(extractedTargetApps), git.Target)

	return extractedBaseApps, extractedTargetApps, time.Since(startTime), nil
}

// renderApp packages a single application's source directory and streams it to
// the repo server, returning the post-processed manifests.
//
// For multi-content-source applications the repo server is called once per
// content source and the resulting manifests are merged before post-processing.
// Ref-only sources (used for $ref value-file paths) are always forwarded to
// every content-source call so that cross-source references keep working.
//
// ApplicationSet resources are handled by reading sources from
// spec.template.spec rather than spec.
//
// prRepo is the URL of the pull-request repository. Sources whose repoURL does
// not match prRepo are rendered via the remote GenerateManifest RPC instead of
// streaming local files (which would not exist for a foreign repository).
func renderApp(
	ctx context.Context,
	repoClient *reposerver.Client,
	app argoapplication.ArgoResource,
	branchByType map[git.BranchType]*git.Branch,
	clusterScopedResources map[schema.GroupKind]bool,
	creds *RepoCreds,
	repoSelector *repository.Selector,
	kubeVersion string,
	apiVersions []string,
	kustomizeBuildOptions string,
	puller chartPuller,
) ([]unstructured.Unstructured, error) {
	branch, ok := branchByType[app.Branch]
	if !ok || branch == nil {
		return nil, fmt.Errorf("unknown branch type: %s", app.Branch)
	}
	branchFolder := branch.FolderName()

	contentSources, refSources, hasMultipleSources, err := splitSources(app)
	if err != nil {
		return nil, fmt.Errorf("failed to split sources: %w", err)
	}

	var allManifestStrings []string

	for i, contentSource := range contentSources {
		request, streamDir, cleanup, err := buildManifestRequestForSource(
			app,
			contentSource,
			refSources,
			hasMultipleSources,
			branchFolder,
			creds,
			manifestRequestRenderContext{
				repoSelector:          repoSelector,
				branch:                branch.Name,
				kubeVersion:           kubeVersion,
				apiVersions:           apiVersions,
				kustomizeBuildOptions: kustomizeBuildOptions,
				puller:                puller,
			},
		)
		if err != nil {
			return nil, fmt.Errorf("failed to build manifest request for content source %d: %w", i, err)
		}

		// streamDir == "" signals that the primary source is a remote chart (e.g. an
		// external Helm registry). In that case we use the regular (non-file-streaming)
		// GenerateManifest RPC so that the repo server fetches the chart itself.
		useRemote := streamDir == ""

		log.Debug().
			Str("App", app.GetLongName()).
			Int("sourceIndex", i).
			Str("streamDir", streamDir).
			Bool("multiSource", request.HasMultipleSources).
			Bool("remoteChart", useRemote).
			Msg("Rendering application source via repo server")

		var manifestStrings []string
		if useRemote {
			manifestStrings, err = repoClient.GenerateManifestsRemote(ctx, request)
		} else {
			paths := localStreamPaths(app, contentSource, branchFolder, streamDir)
			manifestStrings, err = repoClient.GenerateManifests(ctx, streamDir, request, paths...)
		}
		// Clean up the temp dir immediately after the RPC completes - don't defer
		// inside a loop, which would keep all temp dirs alive until renderApp returns.
		if cleanup != nil {
			cleanup()
		}
		if err != nil {
			return nil, fmt.Errorf("repo server returned error for content source %d: %w", i, err)
		}

		allManifestStrings = append(allManifestStrings, manifestStrings...)
	}

	if len(allManifestStrings) == 0 {
		log.Warn().Str("App", app.GetLongName()).Msg("⚠️ Repo server returned no manifests")
		return []unstructured.Unstructured{}, nil
	}

	// Parse JSON manifest strings into unstructured objects.
	manifests := make([]unstructured.Unstructured, 0, len(allManifestStrings))
	for i, raw := range allManifestStrings {
		var obj map[string]any
		if err := json.Unmarshal([]byte(raw), &obj); err != nil {
			return nil, fmt.Errorf("failed to unmarshal manifest %d for %s: %w", i, app.GetLongName(), err)
		}
		if len(obj) == 0 {
			continue
		}
		apiVersion, _, _ := unstructured.NestedString(obj, "apiVersion")
		kind, _, _ := unstructured.NestedString(obj, "kind")
		name, _, _ := unstructured.NestedString(obj, "metadata", "name")
		if apiVersion == "" || kind == "" || name == "" {
			log.Debug().Str("App", app.GetLongName()).Msg("Skipping manifest with missing apiVersion, kind, or name")
			continue
		}
		manifests = append(manifests, unstructured.Unstructured{Object: obj})
	}

	// ── Post-processing (mirrors extract.getManifestsFromApp) ────────────────

	// Remove null metadata fields that some repo server responses include.
	// For example, the nginx-ingress chart returns resources with
	// "metadata": {"annotations": null} which yaml.Marshal would render as
	// "annotations: null" - not present in the old cluster-reconciliation path.
	removeNullMetadataFields(manifests)

	replaceAppIDInManifests(manifests, app.Id, app.Name)

	// Apply ignoreDifferences rules using the shared implementation in pkg/extract.
	extract.ApplyIgnoreDifferences(manifests, app)

	if err := removeArgoCDTrackingID(manifests); err != nil {
		return nil, fmt.Errorf("failed to remove Argo CD tracking ID: %w", err)
	}

	destNamespace, _, _ := unstructured.NestedString(app.Yaml.Object, "spec", "destination", "namespace")
	manifests, err = normalizeNamespaces(manifests, destNamespace, clusterScopedResources, app.GetLongName())
	if err != nil {
		return nil, err
	}

	return manifests, nil
}

// collectRepoURLs extracts all unique repository URLs referenced by the given
// Application resources (from both base and target branches). It inspects
// spec.source.repoURL and spec.sources[*].repoURL. The result is deduplicated
// by the normalised URL form.
//
// NOTE: by the time apps reach the repo-server-extract path, ApplicationSets
// have already been converted to Applications, so we only need to look under
// spec (not spec.template.spec).
func collectRepoURLs(appLists ...[]argoapplication.ArgoResource) []string {
	seen := make(map[string]bool)
	var urls []string

	for _, apps := range appLists {
		for _, app := range apps {
			obj := app.Yaml.Object

			// spec.source.repoURL (single-source apps)
			if repoURL, found, _ := unstructured.NestedString(obj, "spec", "source", "repoURL"); found && repoURL != "" {
				key := normalizeRepoURL(repoURL)
				if !seen[key] {
					seen[key] = true
					urls = append(urls, repoURL)
				}
			}

			// spec.sources[*].repoURL (multi-source apps)
			if sourcesRaw, found, _ := unstructured.NestedSlice(obj, "spec", "sources"); found {
				for _, srcRaw := range sourcesRaw {
					srcMap, ok := srcRaw.(map[string]any)
					if !ok {
						continue
					}
					repoURL, _ := srcMap["repoURL"].(string)
					if repoURL == "" {
						continue
					}
					key := normalizeRepoURL(repoURL)
					if !seen[key] {
						seen[key] = true
						urls = append(urls, repoURL)
					}
				}
			}
		}
	}

	return urls
}

// splitSources parses the application's spec.sources / spec.source and splits
// them into content sources (sources that produce manifests) and ref-only
// sources (sources whose sole purpose is to provide files referenced by $ref/…
// value-file paths in another source).
//
// The returned hasMultipleSources flag reflects whether the original
// Application YAML used spec.sources (true) or spec.source (false), which is
// forwarded verbatim in every ManifestRequest so the repo server knows the
// application's topology.
func splitSources(app argoapplication.ArgoResource) (
	contentSources []v1alpha1.ApplicationSource,
	refSources []v1alpha1.ApplicationSource,
	hasMultipleSources bool,
	err error,
) {
	obj := app.Yaml.Object

	var specPath []string
	switch app.Kind {
	case argoapplication.ApplicationSet:
		specPath = []string{"spec", "template", "spec"}
	default:
		specPath = []string{"spec"}
	}

	var appSources v1alpha1.ApplicationSources

	if sourcesRaw, found, _ := unstructured.NestedSlice(obj, append(specPath, "sources")...); found && len(sourcesRaw) > 0 {
		hasMultipleSources = true
		sourcesBytes, marshalErr := json.Marshal(sourcesRaw)
		if marshalErr != nil {
			return nil, nil, false, fmt.Errorf("failed to marshal spec.sources: %w", marshalErr)
		}
		if unmarshalErr := json.Unmarshal(sourcesBytes, &appSources); unmarshalErr != nil {
			return nil, nil, false, fmt.Errorf("failed to unmarshal ApplicationSources: %w", unmarshalErr)
		}
	} else if sourceRaw, found, _ := unstructured.NestedMap(obj, append(specPath, "source")...); found {
		sourceBytes, marshalErr := json.Marshal(sourceRaw)
		if marshalErr != nil {
			return nil, nil, false, fmt.Errorf("failed to marshal spec.source: %w", marshalErr)
		}
		var singleSource v1alpha1.ApplicationSource
		if unmarshalErr := json.Unmarshal(sourceBytes, &singleSource); unmarshalErr != nil {
			return nil, nil, false, fmt.Errorf("failed to unmarshal ApplicationSource: %w", unmarshalErr)
		}
		appSources = v1alpha1.ApplicationSources{singleSource}
	} else {
		return nil, nil, false, fmt.Errorf("application %s has neither spec.source nor spec.sources", app.GetLongName())
	}

	for _, s := range appSources {
		if s.Ref != "" {
			refSources = append(refSources, s)
		}
		if s.Path != "" || s.Chart != "" || s.Ref == "" {
			contentSources = append(contentSources, s)
		}
	}
	if len(contentSources) == 0 {
		return nil, nil, false, fmt.Errorf("application %s has no content source (all sources are ref-only)", app.GetLongName())
	}

	return contentSources, refSources, hasMultipleSources, nil
}

// buildManifestRequestForSource constructs the ManifestRequest and the
// directory to stream to the repo server for a single content source.
//
// refSources contains all ref-only sources from the same application; they are
// forwarded so the repo server (or local path rewriting) can resolve $ref/…
// value-file paths. hasMultipleSources reflects the original application's
// spec topology and is forwarded verbatim in the request.
//
// For multi-source apps with $ref value files the ref source directories are
// placed under <tempDir>/.refs/<refName>/ and the corresponding $ref/… paths
// in the ManifestRequest are rewritten to relative paths, following the same
// approach used by other tools that integrate with the repo server.
//
// prRepo is the URL of the pull-request repository. When the primary source's
// repoURL does not match prRepo the source files are not present locally;
// in that case the function returns streamDir="" so the caller uses the remote
// GenerateManifest RPC and the repo server fetches the content itself.
//
// cleanup must be called by the caller when the stream directory is no longer
// needed.
// manifestRequestRenderContext groups render-run settings that every
// ManifestRequest needs but that are not specific to a single source. Keeping
// these values together avoids a long positional parameter list where adjacent
// strings or slices can be accidentally swapped at call sites.
type manifestRequestRenderContext struct {
	repoSelector *repository.Selector
	// branch is the revision that PR repo sources were redirected to (see
	// argoapplication.PatchApplication), which is what the local branch folder
	// holds. Empty skips the revision check.
	branch      string
	kubeVersion string
	apiVersions []string
	// kustomizeBuildOptions holds the global `kustomize.buildOptions` value
	// from argocd-cm. Argo CD's API server passes it to the repo server on
	// every request; the repo server never reads the ConfigMap itself.
	kustomizeBuildOptions string
	// puller fetches remote Helm charts so they can be streamed to the repo
	// server together with same-repo $ref value files. When nil, remote charts
	// with ref sources fall back to the unary GenerateManifest RPC.
	puller chartPuller
}

func buildManifestRequestForSource(
	app argoapplication.ArgoResource,
	primarySource v1alpha1.ApplicationSource,
	refSources []v1alpha1.ApplicationSource,
	hasMultipleSources bool,
	branchFolder string,
	creds *RepoCreds,
	renderContext manifestRequestRenderContext,
) (request *repoapiclient.ManifestRequest, streamDir string, cleanup func(), err error) {
	obj := app.Yaml.Object

	var specPath []string
	switch app.Kind {
	case argoapplication.ApplicationSet:
		specPath = []string{"spec", "template", "spec"}
	default:
		specPath = []string{"spec"}
	}

	namespace, _, _ := unstructured.NestedString(obj, append(specPath, "destination", "namespace")...)

	newManifestRequest := func(source *v1alpha1.ApplicationSource) *repoapiclient.ManifestRequest {
		request := &repoapiclient.ManifestRequest{
			Repo:               creds.GetRepo(source.RepoURL),
			Repos:              creds.HelmRepos(source),
			HelmRepoCreds:      creds.HelmRepoCreds(source),
			Revision:           source.TargetRevision,
			AppName:            app.Id,
			Namespace:          namespace,
			ApplicationSource:  source,
			KubeVersion:        renderContext.kubeVersion,
			ApiVersions:        renderContext.apiVersions,
			HasMultipleSources: hasMultipleSources,
			// Applications are patched to the default project before rendering. We
			// allow all source repos here so repo-server does not replace Helm
			// dependency build/download errors with misleading project permission
			// errors when checking dependency repositories.
			ProjectName:        "default",
			ProjectSourceRepos: []string{"*"},
		}
		if renderContext.kustomizeBuildOptions != "" {
			request.KustomizeOptions = &v1alpha1.KustomizeOptions{
				BuildOptions: renderContext.kustomizeBuildOptions,
			}
		}
		return request
	}

	// Fast path: no ref sources.
	// The repo server resolves ApplicationSource.Path relative to the stream root
	// (workDir). For local Helm charts, stream the chart directory as the workDir
	// root and clear Path in the request. This avoids sending unrelated monorepo
	// files to the repo server, which can otherwise fail Argo CD's symlink safety
	// checks before rendering even starts. If a path also contains a kustomization
	// file, keep the branch root because Argo CD discovers it as Kustomize even
	// when Chart.yaml exists for kustomize helmCharts support. We also keep the
	// branch root when the chart's helm.valueFiles reference files outside the
	// chart directory, because those files would otherwise be missing from the
	// narrowed stream (see buildStreamDirForLocalSource).
	//
	// Special case: if the primary source has a Chart field (external Helm
	// registry chart) there are no local files to stream. We signal this by
	// returning an empty streamDir; the caller will use the regular
	// (non-file-streaming) GenerateManifest RPC instead.
	if len(refSources) == 0 {
		if primarySource.Chart != "" {
			// Remote Helm chart - no local files to stream.
			return newManifestRequest(&primarySource), "", nil, nil
		}
		// Cross-repo source: the source's repoURL points at a different
		// repository than the PR repo. Those files are not checked out
		// locally, so we cannot stream them. Fall back to the remote
		// GenerateManifest RPC and let the repo server fetch them itself.
		if !renderContext.isLocalSource(primarySource) {
			log.Debug().
				Str("App", app.GetLongName()).
				Str("sourceRepoURL", primarySource.RepoURL).
				Str("targetRevision", primarySource.TargetRevision).
				Str("prRepo", renderContext.repoSelector.String()).
				Msg("Source is not in the local branch folder (other repo or revision) - using remote RPC")
			return newManifestRequest(&primarySource), "", nil, nil
		}
		streamDir, cleanup, err := buildStreamDirForLocalSource(branchFolder, primarySource, app.Id)
		if err != nil {
			if isLocalSourceMissing(err) {
				log.Warn().
					Str("App", app.GetLongName()).
					Str("sourceRepoURL", primarySource.RepoURL).
					Str("sourcePath", primarySource.Path).
					Str("branchFolder", branchFolder).
					Msg("⚠️ PR repo source is not present in the local branch folder - using remote RPC")
				return newManifestRequest(&primarySource), "", nil, nil
			}
			return nil, "", nil, err
		}
		requestSource := primarySource
		if streamDir != branchFolder {
			requestSource.Path = ""
		}
		return newManifestRequest(&requestSource), streamDir, cleanup, nil
	}
	// Slow path: ref sources present
	//
	// Special case: external Helm chart primary source WITH ref sources.
	// Example pattern (cluster-common-charts ApplicationSet):
	//   sources:
	//     - repoURL: https://github.com/…  ref: local          ← ref source
	//     - chart: cert-manager  repoURL: https://charts.jetstack.io  ← primary
	//       helm.valueFiles: [$local/path/to/values.yaml]
	//
	// We cannot stream a chart: source for GenerateManifestWithFiles directly
	// because the repo server reads Chart.yaml from the tarball root, which is
	// empty (the chart lives in an external registry, not in the tarball).
	//
	// When every ref source lives in the PR repo (issue #441), the value files
	// must come from the local base/target checkout so the diff reflects exactly
	// what this run is comparing. The unary GenerateManifest RPC would make the
	// repo server resolve those refs by fetching from the remote git repository,
	// bypassing the local checkout and risking missing local or not-yet-fetched
	// changes. Instead we pull the chart locally and stream it alongside the ref
	// directories (see buildRemoteChartLocalRefsRequest), rendering with the
	// checked-out value files.
	//
	// When a ref source lives in a different repository (issue #428), its files
	// are not checked out locally, so we keep using the unary GenerateManifest
	// RPC and populate RefSources so the repo server fetches the ref content
	// from its own git cache.
	if primarySource.Chart != "" {
		if renderContext.puller != nil && !hasExternalRefSource(refSources, renderContext) {
			if available, reason := localRefSourcesAvailable(branchFolder, primarySource, refSources); !available {
				log.Warn().
					Str("App", app.GetLongName()).
					Str("branchFolder", branchFolder).
					Str("reason", reason).
					Msg("⚠️ PR repo ref source is not present in the local branch folder - using remote RPC")
				request = newManifestRequest(&primarySource)
				request.RefSources = buildRefSourcesMap(refSources, creds)
				return request, "", nil, nil
			}
			return buildRemoteChartLocalRefsRequest(
				app, primarySource, refSources, branchFolder, creds, renderContext.puller, newManifestRequest)
		}
		request = newManifestRequest(&primarySource)
		request.RefSources = buildRefSourcesMap(refSources, creds)
		return request, "", nil, nil
	}

	// Slow path: ref sources present - cross-repo primary or ref source
	// When the primary source lives in a different repository from the PR, we
	// cannot stream its files locally. Use the remote RPC and let the repo
	// server fetch both the primary content and the ref sources from their
	// respective git caches. Value-file $ref/… paths are left unrewritten.
	// The same applies when a ref source lives outside the PR repository. Copying
	// the local branch folder into .refs would provide the wrong repository
	// content, especially for ref-only sources whose Path is empty.
	if !renderContext.isLocalSource(primarySource) || hasExternalRefSource(refSources, renderContext) {
		log.Debug().
			Str("App", app.GetLongName()).
			Str("sourceRepoURL", primarySource.RepoURL).
			Str("prRepo", renderContext.repoSelector.String()).
			Msg("Source or ref repoURL does not match PR repo (slow path) - using remote RPC")
		request = newManifestRequest(&primarySource)
		request.RefSources = buildRefSourcesMap(refSources, creds)
		return request, "", nil, nil
	}

	if available, reason := localContentAndRefSourcesAvailable(branchFolder, primarySource, refSources); !available {
		log.Warn().
			Str("App", app.GetLongName()).
			Str("sourceRepoURL", primarySource.RepoURL).
			Str("branchFolder", branchFolder).
			Str("reason", reason).
			Msg("⚠️ PR repo source is not present in the local branch folder - using remote RPC")
		request = newManifestRequest(&primarySource)
		request.RefSources = buildRefSourcesMap(refSources, creds)
		return request, "", nil, nil
	}

	// Kustomize can reference directories outside the source path. Stream the
	// existing checkout directly, as on the no-refs path, so those directories
	// remain available without creating and recompressing a per-request copy of
	// the whole checkout. Ref sources are only used by Helm value files and file
	// parameters, so a Kustomize source does not need the .refs staging tree.
	srcContentDir := filepath.Join(branchFolder, primarySource.Path)
	if isKustomizeSource(srcContentDir) {
		return newManifestRequest(&primarySource), branchFolder, nil, nil
	}

	//   <tempDir>/<primarySource.Path>/  ← content source files
	//   <tempDir>/.refs/<refName>/       ← files for each ref source
	tempDir, err := os.MkdirTemp("", "argocd-diff-preview-*")
	if err != nil {
		return nil, "", nil, fmt.Errorf("failed to create temp dir: %w", err)
	}
	cleanup = func() {
		if removeErr := os.RemoveAll(tempDir); removeErr != nil {
			log.Warn().Err(removeErr).Str("dir", tempDir).Msg("Failed to remove temp dir")
		}
	}

	// Copy the content source directory into the temp tree.
	dstContentDir := filepath.Join(tempDir, primarySource.Path)
	if err := copyDir(srcContentDir, dstContentDir); err != nil {
		cleanup()
		return nil, "", nil, fmt.Errorf("failed to copy content source dir %q: %w", srcContentDir, err)
	}
	if err := stageOutOfChartHelmInputs(branchFolder, tempDir, primarySource); err != nil {
		cleanup()
		return nil, "", nil, err
	}

	// Copy only the ref files used by this content source into
	// <tempDir>/.refs/<refName>/.
	refDirs, err := stageRefSources(tempDir, branchFolder, refSources, primarySource)
	if err != nil {
		cleanup()
		return nil, "", nil, err
	}

	// Rewrite $ref/… value-file paths to paths relative to the content dir.
	appDirAbs := filepath.Join(tempDir, primarySource.Path)
	rewrittenSource, err := rewriteRefValueFiles(primarySource, appDirAbs, refDirs, app.GetLongName())
	if err != nil {
		cleanup()
		return nil, "", nil, err
	}

	request = newManifestRequest(&rewrittenSource)
	return request, tempDir, cleanup, nil
}

// buildRemoteChartLocalRefsRequest renders a multi-source Application whose
// primary source is a remote Helm chart and whose $ref value files all come
// from the PR repository (issue #441). The remote chart is pulled into a temp
// directory and streamed to the repo server together with the ref directories,
// so the render uses the value files from the locally checked-out branch.
//
// The returned streamDir must be cleaned up by the caller via cleanup once the
// repo server RPC completes.
func buildRemoteChartLocalRefsRequest(
	app argoapplication.ArgoResource,
	primarySource v1alpha1.ApplicationSource,
	refSources []v1alpha1.ApplicationSource,
	branchFolder string,
	creds *RepoCreds,
	puller chartPuller,
	newManifestRequest func(*v1alpha1.ApplicationSource) *repoapiclient.ManifestRequest,
) (request *repoapiclient.ManifestRequest, streamDir string, cleanup func(), err error) {
	tempDir, err := os.MkdirTemp("", "argocd-diff-preview-chart-*")
	if err != nil {
		return nil, "", nil, fmt.Errorf("failed to create temp dir: %w", err)
	}
	cleanup = func() {
		if removeErr := os.RemoveAll(tempDir); removeErr != nil {
			log.Warn().Err(removeErr).Str("dir", tempDir).Msg("Failed to remove temp dir")
		}
	}

	// Pull the remote chart into the streamed tree.
	chartDir, err := puller.Pull(primarySource, creds, tempDir)
	if err != nil {
		cleanup()
		return nil, "", nil, fmt.Errorf("failed to pull chart for app %s: %w", app.GetLongName(), err)
	}

	// Stage the same-repo ref files used by the chart.
	refDirs, err := stageRefSources(tempDir, branchFolder, refSources, primarySource)
	if err != nil {
		cleanup()
		return nil, "", nil, err
	}

	// Render the pulled chart as a local path chart: clear Chart, point Path at
	// the extracted chart directory, and adopt the PR repository URL (the refs
	// are same-repo, so they identify it) instead of the chart registry URL.
	rewrittenSource := primarySource
	rewrittenSource.Chart = ""
	relChartPath, err := filepath.Rel(tempDir, chartDir)
	if err != nil {
		cleanup()
		return nil, "", nil, fmt.Errorf("failed to compute chart path: %w", err)
	}
	rewrittenSource.Path = relChartPath
	if len(refSources) > 0 {
		rewrittenSource.RepoURL = refSources[0].RepoURL
	}

	// Rewrite $ref/… value-file paths to paths relative to the chart directory.
	rewrittenSource, err = rewriteRefValueFiles(rewrittenSource, chartDir, refDirs, app.GetLongName())
	if err != nil {
		cleanup()
		return nil, "", nil, err
	}

	return newManifestRequest(&rewrittenSource), tempDir, cleanup, nil
}

// stageRefSources stages referenced Helm files from the repository root,
// regardless of the ref source's Path. Dynamic paths need the checkout tree
// because their filenames are only known at render time.
func stageRefSources(tempDir, branchFolder string, refSources []v1alpha1.ApplicationSource, primarySource v1alpha1.ApplicationSource) (map[string]string, error) {
	refDirs := make(map[string]string, len(refSources))
	for _, ref := range refSources {
		if !filepath.IsLocal(ref.Ref) || ref.Ref == "." || filepath.Base(ref.Ref) != ref.Ref {
			return nil, fmt.Errorf("invalid ref name %q", ref.Ref)
		}
		refDirs[ref.Ref] = filepath.Join(tempDir, ".refs", ref.Ref)
	}
	if primarySource.Helm == nil {
		return refDirs, nil
	}

	type refPathToStage struct {
		path            string
		ignoreIfMissing bool
	}
	refPaths := make([]refPathToStage, 0, len(primarySource.Helm.ValueFiles)+len(primarySource.Helm.FileParameters))
	for _, valueFile := range primarySource.Helm.ValueFiles {
		refPaths = append(refPaths, refPathToStage{path: valueFile, ignoreIfMissing: primarySource.Helm.IgnoreMissingValueFiles})
	}
	for _, fileParameter := range primarySource.Helm.FileParameters {
		refPaths = append(refPaths, refPathToStage{path: fileParameter.Path})
	}
	dynamicRefs := map[string]struct{}{}
	for _, ref := range refPaths {
		if name, path, ok := splitRefPath(ref.path); ok && isDynamicRefPath(path) {
			dynamicRefs[name] = struct{}{}
		}
	}
	stagedFiles := map[string]struct{}{}
	var checkout *os.Root
	for _, refPathToStage := range refPaths {
		refValuePath := refPathToStage.path
		refName, refPath, ok := splitRefPath(refValuePath)
		if !ok {
			if strings.HasPrefix(refValuePath, "$") {
				return nil, fmt.Errorf("invalid ref path %q", refValuePath)
			}
			continue
		}
		_, found := refDirs[refName]
		if !found {
			return nil, fmt.Errorf("ref path %q references unknown ref %q", refValuePath, refName)
		}
		if checkout == nil {
			var err error
			checkout, err = os.OpenRoot(branchFolder)
			if err != nil {
				return nil, fmt.Errorf("failed to open ref repository: %w", err)
			}
			defer func() {
				if err := checkout.Close(); err != nil {
					log.Warn().Err(err).Msg("Failed to close ref repository")
				}
			}()
		}

		if isDynamicRefPath(refPath) {
			continue
		}

		relPath, err := resolveRefFilePath(refPath)
		if err != nil {
			return nil, fmt.Errorf("invalid ref path %q for source %q: %w", refValuePath, refName, err)
		}
		info, err := checkout.Stat(relPath)
		if err != nil {
			if refPathToStage.ignoreIfMissing && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("failed to inspect ref path %q from source %q: %w", refValuePath, refName, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("ref path %q from source %q is not a regular file", refValuePath, refName)
		}
		// A dynamic ref stages the tree once, including its static files.
		if _, dynamic := dynamicRefs[refName]; dynamic {
			continue
		}
		stagingKey := refName + "\x00" + relPath
		if _, staged := stagedFiles[stagingKey]; staged {
			continue
		}
		if err := copyRefFile(checkout, relPath, filepath.Join(refDirs[refName], relPath)); err != nil {
			return nil, fmt.Errorf("failed to stage ref path %q from source %q: %w", refValuePath, refName, err)
		}
		stagedFiles[stagingKey] = struct{}{}
	}
	for refName := range dynamicRefs {
		if err := copyRefTree(checkout, refDirs[refName]); err != nil {
			return nil, fmt.Errorf("failed to stage dynamic ref source %q: %w", refName, err)
		}
	}
	return refDirs, nil
}

func isDynamicRefPath(path string) bool {
	return strings.Contains(path, "$")
}

// copyRefTree keeps usable checkout-local links as links instead of following
// them. Unrelated missing or out-of-checkout targets are not staged.
func copyRefTree(checkout *os.Root, dst string) error {
	return fs.WalkDir(checkout.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() == ".git" {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel := filepath.FromSlash(path)
		target := filepath.Join(dst, rel)
		switch {
		case entry.IsDir():
			return os.MkdirAll(target, 0o755)
		case entry.Type()&os.ModeSymlink != 0:
			if _, err := checkout.Stat(rel); err != nil {
				return nil
			}
			link, err := checkout.Readlink(rel)
			if err != nil {
				return err
			}
			if filepath.IsAbs(link) || !filepath.IsLocal(filepath.Join(filepath.Dir(rel), link)) {
				return nil
			}
			return os.Symlink(link, target)
		case entry.Type().IsRegular():
			return copyRefFile(checkout, rel, target)
		default:
			return nil
		}
	})
}

func copyRefFile(checkout *os.Root, src, dst string) (err error) {
	r, err := checkout.Open(src)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := r.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()
	return writeStagedFile(r, dst)
}

func resolveRefFilePath(refPath string) (string, error) {
	if filepath.IsAbs(refPath) {
		return "", errors.New("absolute paths are not allowed")
	}
	if !filepath.IsLocal(refPath) {
		return "", errors.New("path escapes the ref source root")
	}
	return filepath.Clean(refPath), nil
}

// rewriteRefValueFiles returns a copy of source whose Helm $ref paths are
// rewritten to filesystem paths relative to appDirAbs. Value files and file
// parameters that do not use refs are left untouched.
func rewriteRefValueFiles(
	source v1alpha1.ApplicationSource,
	appDirAbs string,
	refDirs map[string]string,
	appLongName string,
) (v1alpha1.ApplicationSource, error) {
	if source.Helm == nil {
		return source, nil
	}
	rewritten := make([]string, len(source.Helm.ValueFiles))
	copy(rewritten, source.Helm.ValueFiles)
	for i, vf := range rewritten {
		if !strings.HasPrefix(vf, "$") {
			continue
		}
		refName, refPath, ok := splitRefPath(vf)
		if !ok {
			continue
		}
		refLocalDir, known := refDirs[refName]
		if !known {
			return source, fmt.Errorf("value file %q references unknown ref %q in app %s", vf, refName, appLongName)
		}
		relPath, err := filepath.Rel(appDirAbs, filepath.Join(refLocalDir, refPath))
		if err != nil {
			return source, fmt.Errorf("failed to compute relative path for ref value file: %w", err)
		}
		rewritten[i] = relPath
	}
	helmCopy := *source.Helm
	helmCopy.ValueFiles = rewritten
	helmCopy.FileParameters = append([]v1alpha1.HelmFileParameter(nil), source.Helm.FileParameters...)
	for i := range helmCopy.FileParameters {
		fileParameter := &helmCopy.FileParameters[i]
		if !strings.HasPrefix(fileParameter.Path, "$") {
			continue
		}
		refName, refPath, ok := splitRefPath(fileParameter.Path)
		if !ok {
			continue
		}
		refLocalDir, known := refDirs[refName]
		if !known {
			return source, fmt.Errorf("file parameter %q references unknown ref %q in app %s", fileParameter.Path, refName, appLongName)
		}
		relPath, err := filepath.Rel(appDirAbs, filepath.Join(refLocalDir, refPath))
		if err != nil {
			return source, fmt.Errorf("failed to compute relative path for ref file parameter: %w", err)
		}
		fileParameter.Path = relPath
	}
	source.Helm = &helmCopy
	return source, nil
}

func buildStreamDirForLocalSource(branchFolder string, source v1alpha1.ApplicationSource, appName string) (streamDir string, cleanup func(), err error) {
	if source.Path == "" {
		return branchFolder, nil, nil
	}

	sourceDir := filepath.Join(branchFolder, source.Path)
	if _, err := os.Stat(sourceDir); err != nil {
		return "", nil, fmt.Errorf("failed to inspect source dir %q: %w", sourceDir, err)
	}
	// The repo server applies these overrides before rendering. Do not narrow
	// the stream based only on the unmerged application source.
	if hasSourceOverrides(sourceDir, appName) {
		return branchFolder, nil, nil
	}
	if isLocalHelmChart(sourceDir) && !isKustomizeSource(sourceDir) && !hasOutOfChartHelmInput(branchFolder, sourceDir, source) {
		return sourceDir, nil, nil
	}

	return branchFolder, nil, nil
}

func hasSourceOverrides(sourceDir, appName string) bool {
	_, err := os.Lstat(filepath.Join(sourceDir, ".argocd-source.yaml"))
	if !errors.Is(err, os.ErrNotExist) {
		return true
	}
	if appName == "" {
		return false
	}
	_, err = os.Lstat(filepath.Join(sourceDir, ".argocd-source-"+appName+".yaml"))
	return !errors.Is(err, os.ErrNotExist)
}

// stageOutOfChartHelmInputs keeps explicitly named checkout files reachable
// when a local chart is staged alongside refs. The chart itself was already
// copied, and ref paths are handled separately by stageRefSources.
func stageOutOfChartHelmInputs(branchFolder, streamDir string, source v1alpha1.ApplicationSource) error {
	var checkout *os.Root
	for _, inputPath := range helmInputPaths(source) {
		if inputPath == "" || strings.HasPrefix(inputPath, "$") {
			continue
		}
		if u, err := url.Parse(inputPath); err == nil && u.Scheme != "" {
			continue
		}
		rel := filepath.Join(source.Path, inputPath)
		if filepath.IsAbs(inputPath) {
			rel = filepath.Clean(strings.TrimLeft(inputPath, string(os.PathSeparator)))
		}
		// Out-of-repository paths and missing files remain for the renderer to
		// reject or ignore. Do not copy from outside the checkout.
		if !filepath.IsLocal(rel) || rel == ".git" || strings.HasPrefix(rel, ".git"+string(os.PathSeparator)) {
			continue
		}
		chartRelative, err := filepath.Rel(filepath.Clean(source.Path), rel)
		if err != nil {
			return err
		}
		if filepath.IsLocal(chartRelative) {
			continue
		}
		if checkout == nil {
			checkout, err = os.OpenRoot(branchFolder)
			if err != nil {
				return fmt.Errorf("failed to open Helm source checkout: %w", err)
			}
			defer func() {
				if err := checkout.Close(); err != nil {
					log.Warn().Err(err).Msg("Failed to close Helm source checkout")
				}
			}()
		}
		info, err := checkout.Stat(rel)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("failed to inspect Helm input %q: %w", inputPath, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if err := copyRefFile(checkout, rel, filepath.Join(streamDir, rel)); err != nil {
			return fmt.Errorf("failed to stage Helm input %q: %w", inputPath, err)
		}
	}
	return nil
}

func helmInputPaths(source v1alpha1.ApplicationSource) []string {
	if source.Helm == nil {
		return nil
	}
	paths := make([]string, 0, len(source.Helm.ValueFiles)+len(source.Helm.FileParameters))
	paths = append(paths, source.Helm.ValueFiles...)
	for _, param := range source.Helm.FileParameters {
		paths = append(paths, param.Path)
	}
	return paths
}

// hasOutOfChartHelmInput reports whether a Helm value file or file parameter
// resolves to a path outside the chart directory (sourceDir). Argo CD resolves
// a leading-slash value file relative to the repository root and a relative
// value file relative to the chart (app) directory, so a value file can escape
// the chart directory either via an absolute "/path" or a relative "../path".
//
// When an input file lives outside the chart directory, narrowing the repo
// server stream to only the chart directory would drop that file from the
// tarball and the render would fail with "no such file or directory". In that
// case the caller must keep streaming the whole branch folder so the
// out-of-chart value files remain reachable. URL value files (e.g. https://…)
// are remote and never force the branch root.
func hasOutOfChartHelmInput(branchFolder, sourceDir string, source v1alpha1.ApplicationSource) bool {
	if source.Helm == nil {
		return false
	}

	absSourceDir, err := filepath.Abs(sourceDir)
	if err != nil {
		// If we cannot reason about the path, fall back to the safe behaviour
		// of streaming the whole branch folder.
		return true
	}
	chartRoot := absSourceDir + string(os.PathSeparator)

	for _, inputPath := range helmInputPaths(source) {
		if inputPath == "" {
			continue
		}
		// Skip $ref paths - this function is only reached on the fast
		// path where there are no ref sources, but be defensive.
		if strings.HasPrefix(inputPath, "$") {
			continue
		}
		// Skip remote URLs (e.g. https://...). A URL has a scheme
		// and is fetched by the repo server, not read from the tarball.
		if u, parseErr := url.Parse(inputPath); parseErr == nil && u.Scheme != "" {
			continue
		}

		var resolved string
		if filepath.IsAbs(inputPath) {
			// Leading-slash value files are resolved relative to the repo root.
			abs, absErr := filepath.Abs(branchFolder)
			if absErr != nil {
				return true
			}
			resolved = filepath.Join(abs, inputPath)
		} else {
			// Relative value files are resolved relative to the chart directory.
			resolved = filepath.Join(absSourceDir, inputPath)
		}

		if resolved != absSourceDir && !strings.HasPrefix(resolved+string(os.PathSeparator), chartRoot) {
			return true
		}
	}

	return false
}

func isLocalHelmChart(sourceDir string) bool {
	info, err := os.Stat(filepath.Join(sourceDir, "Chart.yaml"))
	return err == nil && !info.IsDir()
}

func isKustomizeSource(sourceDir string) bool {
	for _, filename := range []string{"kustomization.yaml", "kustomization.yml", "Kustomization"} {
		info, err := os.Stat(filepath.Join(sourceDir, filename))
		if err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

// splitRefPath splits a $refName/path/to/file value-file string into
// (refName, path/to/file, true), or returns ("", "", false) if the string
// doesn't match the expected pattern. A ref with no sub-path (e.g. "$cfg"
// with no trailing "/") is considered invalid and returns false.
func splitRefPath(valueFile string) (refName, path string, ok bool) {
	rest, hasPrefix := strings.CutPrefix(valueFile, "$")
	if !hasPrefix {
		return
	}
	refName, path, ok = strings.Cut(rest, "/")
	if !ok {
		// No sub-path after the ref name - this is a malformed value file
		// (e.g. "$cfg" instead of "$cfg/values.yaml"). A path pointing at a
		// ref directory root is not a valid file reference, so treat it as
		// unrecognised.
		return "", "", false
	}
	return refName, path, true
}

func buildRefSourcesMap(refSources []v1alpha1.ApplicationSource, creds *RepoCreds) map[string]*v1alpha1.RefTarget {
	refSourcesMap := make(map[string]*v1alpha1.RefTarget, len(refSources))
	for _, ref := range refSources {
		refSourcesMap["$"+ref.Ref] = &v1alpha1.RefTarget{
			Repo:           *creds.GetRepo(ref.RepoURL),
			TargetRevision: ref.TargetRevision,
		}
	}
	return refSourcesMap
}

// isLocalSource reports whether a source's files are in the local branch
// folder: it is in the PR repo and points at the branch being rendered. A PR
// repo source whose targetRevision was not redirected (it is not in
// --redirect-target-revisions, e.g. an app pinned to a commit) points at a
// revision the checkout does not hold, so the repo server must fetch it.
func (c manifestRequestRenderContext) isLocalSource(source v1alpha1.ApplicationSource) bool {
	if !c.repoSelector.Matches(source.RepoURL) {
		return false
	}
	return c.branch == "" || source.TargetRevision == c.branch
}

func hasExternalRefSource(refSources []v1alpha1.ApplicationSource, renderContext manifestRequestRenderContext) bool {
	for _, ref := range refSources {
		if !renderContext.isLocalSource(ref) {
			return true
		}
	}
	return false
}

// copyDir recursively copies src into dst, creating dst if needed.
func copyDir(src, dst string) error {
	return filepath.Walk(src, func(srcPath string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		// Git metadata is never rendered and can be much larger than the
		// working tree. The tarball compressor excludes it too, but skipping it
		// here prevents needless temporary-disk I/O during staging.
		if info.IsDir() && info.Name() == ".git" {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(src, srcPath)
		if err != nil {
			return err
		}
		dstPath := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(dstPath, 0o755)
		}
		// filepath.Walk does not follow symlinks, so info describes the link
		// itself (IsDir() is false even when it points at a directory). Passing
		// such a link to copyFile would os.Open() the target directory and
		// io.Copy() it, which fails with EISDIR ("is a directory"). Resolve the
		// link and, when it targets a directory, recurse so the directory's
		// contents are materialized at the destination — matching how Argo CD's
		// repo-server reads a chart's on-disk content. This is common in charts
		// that vendor assets via directory symlinks (e.g. files/sql -> ../../sql).
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Stat(srcPath)
			if err != nil {
				return err
			}
			if target.IsDir() {
				resolved, err := filepath.EvalSymlinks(srcPath)
				if err != nil {
					return err
				}
				return copyDir(resolved, dstPath)
			}
		}
		return copyFile(srcPath, dstPath)
	})
}

// copyFile copies a single file from src to dst, creating parent directories.
func copyFile(src, dst string) (err error) {
	r, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := r.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()
	return writeStagedFile(r, dst)
}

func writeStagedFile(r io.Reader, dst string) (err error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	w, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := w.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()
	_, err = io.Copy(w, r)
	return err
}

// replaceAppIDInManifests replaces the app ID with the app name in all
// annotation values, mirroring the behaviour in pkg/extract.
func replaceAppIDInManifests(manifests []unstructured.Unstructured, appID, appName string) {
	for i := range manifests {
		annotations := manifests[i].GetAnnotations()
		if annotations == nil {
			continue
		}
		for k, v := range annotations {
			if v == appID {
				annotations[k] = appName
			}
		}
		manifests[i].SetAnnotations(annotations)
	}
}

// removeNullMetadataFields removes metadata sub-fields (annotations, labels,
// finalizers, managedFields, ownerReferences) that the repo server serialises
// as JSON null. yaml.Marshal preserves null values as "field: null" which
// doesn't match the output from the old cluster-reconciliation path.
func removeNullMetadataFields(manifests []unstructured.Unstructured) {
	nullableFields := []string{"annotations", "labels", "finalizers", "managedFields", "ownerReferences"}
	for i := range manifests {
		meta, ok, _ := unstructured.NestedMap(manifests[i].Object, "metadata")
		if !ok {
			continue
		}
		for _, field := range nullableFields {
			if v, exists := meta[field]; exists && v == nil {
				unstructured.RemoveNestedField(manifests[i].Object, "metadata", field)
			}
		}
	}
}

// removeArgoCDTrackingID removes the "argocd.argoproj.io/tracking-id" annotation
// from all manifests.
func removeArgoCDTrackingID(manifests []unstructured.Unstructured) error {
	for i := range manifests {
		annotations := manifests[i].GetAnnotations()
		if annotations == nil {
			continue
		}
		for key := range annotations {
			if key == common.AnnotationKeyAppInstance {
				delete(annotations, key)
			}
		}
		if len(annotations) == 0 {
			// Remove the key entirely so we don't emit "annotations: null" in the YAML/JSON output.
			unstructured.RemoveNestedField(manifests[i].Object, "metadata", "annotations")
		} else {
			manifests[i].SetAnnotations(annotations)
		}
	}
	return nil
}

// normalizeNamespaces uses Argo CD's NormalizeTargetObjects to normalise
// namespaces on manifests, mirroring the same function in pkg/extract.
func normalizeNamespaces(
	manifests []unstructured.Unstructured,
	destNamespace string,
	clusterScopedResources map[schema.GroupKind]bool,
	appName string,
) ([]unstructured.Unstructured, error) {
	ptrManifests := make([]*unstructured.Unstructured, len(manifests))
	for i := range manifests {
		ptrManifests[i] = &manifests[i]
	}

	provider := &resourceInfoProvider{clusterScopedByGk: clusterScopedResources}
	// The app instance callback is a no-op: the diff should show the rendered manifests,
	// not tracking metadata that Argo CD's controller would add when it changes a namespace.
	noopSetAppInstance := func(*unstructured.Unstructured) error { return nil }
	deduped, conditions, err := controller.NormalizeTargetObjects(destNamespace, ptrManifests, provider, noopSetAppInstance)
	if err != nil {
		return nil, fmt.Errorf("failed to normalise namespaces: %w", err)
	}

	for _, cond := range conditions {
		log.Warn().Str("App", appName).Msgf("Duplicate resource warning: %s", cond.Message)
	}

	result := make([]unstructured.Unstructured, len(deduped))
	for i, ptr := range deduped {
		result[i] = *ptr
	}
	return result, nil
}
