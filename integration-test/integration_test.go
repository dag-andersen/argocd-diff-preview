package integration_test

import (
	"bytes"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// Flags for test configuration
var (
	update                  = flag.Bool("update", false, "update expected output files with actual output")
	useDocker               = flag.Bool("docker", false, "use Docker instead of Go binary")
	debug                   = flag.Bool("debug", false, "enable debug mode for the tool")
	createCluster           = flag.Bool("create-cluster", false, "force creation of a new cluster (deletes existing one)")
	renderMode              = flag.String("render-method", "", "force all tests to use a specific render mode (cli, server-api, repo-server-api)")
	binaryPath              = flag.String("binary", "./bin/argocd-diff-preview", "path to the Go binary (relative to repo root)")
	dockerImage             = flag.String("image", "argocd-diff-preview", "Docker image name to use")
	localRepoServerFixtures = flag.Bool("local-repo-server-fixtures", false, "run only repo-server-api integration cases with checked-in fixtures")
)

// Test configuration constants
const (
	defaultGitHubOrg    = "dag-andersen"
	defaultGitOpsRepo   = "argocd-diff-preview"
	defaultTimeout      = "90"
	defaultLineCount    = "10"
	defaultMaxDiffLen   = "65536"
	defaultTitle        = "Argo CD Diff Preview"
	argocdNamespace     = "argocd-diff-preview"
	clusterName         = "argocd-diff-preview"
	fixtureChartVersion = "10.20.9"
)

// TestCase defines a single integration test case
type TestCase struct {
	Name                       string
	TargetBranch               string
	BaseBranch                 string
	UseLocalFixtures           bool   // Copy the case's fixtures instead of cloning Git branches
	Suffix                     string // Used for multiple test variations on same branch
	LineCount                  string
	DiffIgnore                 string
	FilesChanged               string
	Selector                   string
	FileRegex                  string
	Title                      string
	KindOptions                string
	CreateCluster              string
	MaxDiffLength              string
	WatchIfNoWatchPatternFound string
	AutoDetectFilesChanged     string
	IgnoreInvalidWatchPattern  string
	HideDeletedAppDiff         string
	IgnoreResources            string
	IgnoreArrayOrder           string // --ignore-array-order (comma-separated JSONPaths)
	ArgocdLoginOptions         string
	ArgocdAuthToken            string // Auth token for Argo CD (if set, will be used instead of login)
	RenderMethod               string // "cli", "server-api", "repo-server-api", or "" to use global flag
	DisableClusterRoles        string // Use no-cluster-roles/values.yaml (sets createClusterRoles: false)
	ArgocdConfigDir            string // Custom argocd-config directory (relative to integration-test/); overrides auto-derived path
	ArgocdConfigDirAPIMode     string // Custom argocd-config directory for API render modes; falls back to ArgocdConfigDir when empty
	ArgocdUIURL                string // Argo CD URL for generating application links in diff output
	TraverseAppOfApps          string // If "true", enables recursive child app discovery (--traverse-app-of-apps)
	IncludeHelmHooks           string // If "true", keeps helm.sh/hook resources in the output (--include-helm-hooks)
	RepoRegex                  string // If set, use --repo-regex instead of --repo
	GitHubRepo                 string // "owner/repo" to clone the test branches from (and pass as --repo); defaults to dag-andersen/argocd-diff-preview
	ExpectFailure              bool   // If true, the test is expected to fail
}

type RunDirs struct {
	Root         string
	BaseBranch   string
	TargetBranch string
	Output       string
	Secrets      string
	Temp         string
	KindConfig   string
}

// testCases defines all integration test cases matching the Makefile
var testCases = []TestCase{
	{
		Name:                       "generated-refactor/target-1",
		BaseBranch:                 "integration-test/generated-refactor/base",
		TargetBranch:               "integration-test/generated-refactor/target",
		Suffix:                     "-1",
		UseLocalFixtures:           true,
		RenderMethod:               "repo-server-api",
		WatchIfNoWatchPatternFound: "true",
	},
	{
		Name:                       "generated-refactor-watched-change/target",
		BaseBranch:                 "integration-test/generated-refactor-watched-change/base",
		TargetBranch:               "integration-test/generated-refactor-watched-change/target",
		UseLocalFixtures:           true,
		RenderMethod:               "repo-server-api",
		WatchIfNoWatchPatternFound: "true",
	},
	// The output must report only two renders (the changed app on both branches).
	// Rendering the identical pinned pair would leave the diff itself unchanged.
	{
		Name:                   "generated-no-changed-files/target",
		BaseBranch:             "integration-test/generated-no-changed-files/base",
		TargetBranch:           "integration-test/generated-no-changed-files/target",
		UseLocalFixtures:       true,
		RenderMethod:           "repo-server-api",
		AutoDetectFilesChanged: "false",
	},
	// Repo-server mode streams the fixture files directly, so this case can
	// reproduce the manifest-only change without publishing data branches.
	{
		Name:                       "branch-22/target",
		BaseBranch:                 "integration-test/branch-22/base",
		TargetBranch:               "integration-test/branch-22/target",
		UseLocalFixtures:           true,
		RenderMethod:               "repo-server-api",
		WatchIfNoWatchPatternFound: "false",
	},
	{
		Name:                       "helm-file-parameter/target",
		BaseBranch:                 "integration-test/helm-file-parameter/base",
		TargetBranch:               "integration-test/helm-file-parameter/target",
		UseLocalFixtures:           true,
		RenderMethod:               "repo-server-api",
		WatchIfNoWatchPatternFound: "false",
	},
	{
		Name:                       "helm-mixed-value-files/target",
		BaseBranch:                 "integration-test/helm-mixed-value-files/base",
		TargetBranch:               "integration-test/helm-mixed-value-files/target",
		UseLocalFixtures:           true,
		RenderMethod:               "repo-server-api",
		WatchIfNoWatchPatternFound: "false",
	},
	{
		Name:                       "helm-source-override/target",
		BaseBranch:                 "integration-test/helm-source-override/base",
		TargetBranch:               "integration-test/helm-source-override/target",
		UseLocalFixtures:           true,
		RenderMethod:               "repo-server-api",
		WatchIfNoWatchPatternFound: "false",
	},
	{
		Name:          "branch-1/target-1",
		TargetBranch:  "integration-test/branch-1/target",
		BaseBranch:    "integration-test/branch-1/base",
		Suffix:        "-1",
		LineCount:     "3",
		KindOptions:   "--name tests --config=./kind-config/options.yaml",
		CreateCluster: "true",
	},
	{
		Name:         "branch-1/target-2",
		TargetBranch: "integration-test/branch-1/target",
		BaseBranch:   "integration-test/branch-1/base",
		Suffix:       "-2",
		DiffIgnore:   "image",
	},
	{
		Name:               "branch-1/target-3",
		TargetBranch:       "integration-test/branch-1/target",
		BaseBranch:         "integration-test/branch-1/base",
		Suffix:             "-3",
		HideDeletedAppDiff: "true",
		ArgocdLoginOptions: "--insecure",
		ArgocdUIURL:        "https://argocd.example.com",
	},
	{
		Name:         "branch-2/target-1",
		TargetBranch: "integration-test/branch-2/target",
		BaseBranch:   "integration-test/branch-2/base",
		Suffix:       "-1",
	},
	// Same branches with --include-helm-hooks: the chart's helm test hook Pod is
	// renamed along with the Deployment and now shows up in the diff.
	{
		Name:             "branch-2/target-2",
		TargetBranch:     "integration-test/branch-2/target",
		BaseBranch:       "integration-test/branch-2/base",
		Suffix:           "-2",
		IncludeHelmHooks: "true",
		RenderMethod:     "server-api",
	},
	{
		Name:         "branch-3/target",
		TargetBranch: "integration-test/branch-3/target",
		BaseBranch:   "integration-test/branch-3/base",
	},
	{
		Name:         "branch-4/target",
		TargetBranch: "integration-test/branch-4/target",
		BaseBranch:   "integration-test/branch-4/base",
		Title:        "integration-test/branch-4",
	},
	{
		Name:                       "branch-5/target-1",
		TargetBranch:               "integration-test/branch-5/target",
		BaseBranch:                 "integration-test/branch-5/base",
		Suffix:                     "-1",
		FilesChanged:               "examples/helm/values/filtered.yaml",
		WatchIfNoWatchPatternFound: "false",
	},
	// Also covers same-repository root $ref staging. The small repo-server
	// archive limit only passes when the referenced values file is staged instead
	// of copying the entire repository into .refs/local-files.
	{
		Name:                       "branch-5/target-2",
		TargetBranch:               "integration-test/branch-5/target",
		BaseBranch:                 "integration-test/branch-5/base",
		Suffix:                     "-2",
		FilesChanged:               "examples/helm/applications/watch-pattern/valid-regex.yaml",
		WatchIfNoWatchPatternFound: "false",
		RenderMethod:               "repo-server-api",
		ArgocdConfigDir:            "ref-staging-size-limit",
	},
	{
		Name:                       "branch-5/target-3",
		TargetBranch:               "integration-test/branch-5/target",
		BaseBranch:                 "integration-test/branch-5/base",
		Suffix:                     "-3",
		FilesChanged:               "something/else.yaml",
		WatchIfNoWatchPatternFound: "false",
	},
	{
		Name:         "branch-5/target-4",
		TargetBranch: "integration-test/branch-5/target",
		BaseBranch:   "integration-test/branch-5/base",
		Suffix:       "-4",
		Selector:     "team=my-team",
		ArgocdUIURL:  "https://argocd.example.com",
	},
	{
		Name:         "branch-5/target-5",
		TargetBranch: "integration-test/branch-5/target",
		BaseBranch:   "integration-test/branch-5/base",
		Suffix:       "-5",
		Selector:     "team=other-team",
		Title:        "integration-test/branch-5",
	},
	{
		Name:         "branch-5/target-6",
		TargetBranch: "integration-test/branch-5/target",
		BaseBranch:   "integration-test/branch-5/base",
		Suffix:       "-6",
		FileRegex:    ".*labels\\.yaml",
	},
	{
		Name:         "branch-5/target-7",
		TargetBranch: "integration-test/branch-5/target",
		BaseBranch:   "integration-test/branch-5/base",
		Suffix:       "-7",
		FileRegex:    "this-does-not-exist\\.yaml",
	},
	{
		Name:         "branch-5/target-8",
		TargetBranch: "integration-test/branch-5/target",
		BaseBranch:   "integration-test/branch-5/base",
		Suffix:       "-8",
		FilesChanged: "something/else.yaml",
	},
	{
		Name:         "branch-5/target-9",
		TargetBranch: "integration-test/branch-5/target",
		BaseBranch:   "integration-test/branch-5/base",
		Suffix:       "-9",
		RenderMethod: "server-api",
	},
	{
		Name:         "branch-6/target",
		TargetBranch: "integration-test/branch-6/target",
		BaseBranch:   "integration-test/branch-6/base",
	},
	{
		Name:                       "branch-7/target",
		TargetBranch:               "integration-test/branch-7/target",
		BaseBranch:                 "integration-test/branch-7/base",
		FilesChanged:               "examples/helm/values/filtered.yaml",
		WatchIfNoWatchPatternFound: "false",
	},
	{
		Name:                       "branch-8/target",
		TargetBranch:               "integration-test/branch-8/target",
		BaseBranch:                 "integration-test/branch-8/base",
		FilesChanged:               "examples/git-generator/resources/folder2/deployment.yaml,examples/git-generator/resources/folder3/deployment.yaml",
		ArgocdUIURL:                "https://argocd.example.com",
		WatchIfNoWatchPatternFound: "false",
	},
	{
		Name:          "branch-9/target-1",
		TargetBranch:  "integration-test/branch-9/target",
		BaseBranch:    "integration-test/branch-9/base",
		Suffix:        "-1",
		MaxDiffLength: "10000",
	},
	{
		Name:                       "branch-9/target-2",
		TargetBranch:               "integration-test/branch-9/target",
		BaseBranch:                 "integration-test/branch-9/base",
		Suffix:                     "-2",
		FilesChanged:               "examples/external-chart/nginx.yaml",
		MaxDiffLength:              "900",
		WatchIfNoWatchPatternFound: "false",
	},
	// Tests that a large summary gets truncated when --max-diff-length is very small.
	// Branch-9 deletes 9 apps, producing a ~200 char summary that won't fit in 400 chars
	// after template overhead, forcing summary truncation.
	{
		Name:          "branch-9/target-3",
		TargetBranch:  "integration-test/branch-9/target",
		BaseBranch:    "integration-test/branch-9/base",
		Suffix:        "-3",
		MaxDiffLength: "400",
		RepoRegex:     "go.*diff-pre",
	},
	{
		Name:                       "branch-10/target-1",
		TargetBranch:               "integration-test/branch-10/target",
		BaseBranch:                 "integration-test/branch-10/base",
		Suffix:                     "-1",
		FilesChanged:               "examples/ignore-differences/app.yaml",
		WatchIfNoWatchPatternFound: "false",
	},
	{
		Name:                       "branch-11/target-1",
		TargetBranch:               "integration-test/branch-11/target",
		BaseBranch:                 "integration-test/branch-11/base",
		Suffix:                     "-1",
		WatchIfNoWatchPatternFound: "false",
	},
	{
		Name:                       "branch-12/target-1",
		TargetBranch:               "integration-test/branch-12/target",
		BaseBranch:                 "integration-test/branch-12/base",
		Suffix:                     "-1",
		DiffIgnore:                 "annotations",
		WatchIfNoWatchPatternFound: "false",
		ArgocdConfigDir:            "with-servicemonitor-crd",
		ArgocdConfigDirAPIMode:     "with-servicemonitor-crd-no-cluster-roles",
	},
	{
		Name:                       "branch-12/target-2",
		TargetBranch:               "integration-test/branch-12/target",
		BaseBranch:                 "integration-test/branch-12/base",
		Suffix:                     "-2",
		DiffIgnore:                 "annotations",
		WatchIfNoWatchPatternFound: "false",
		IgnoreResources:            "*:CustomResourceDefinition:*,:ConfigMap:argocd-cm",
		ArgocdConfigDir:            "with-servicemonitor-crd",
		ArgocdConfigDirAPIMode:     "with-servicemonitor-crd-no-cluster-roles",
	},
	{
		Name:         "branch-13/target-1",
		TargetBranch: "integration-test/branch-13/target",
		BaseBranch:   "integration-test/branch-13/base",
		Suffix:       "-1",
		RepoRegex:    "-diff-",
	},
	{
		Name:         "branch-13/target-2",
		TargetBranch: "integration-test/branch-13/target",
		BaseBranch:   "integration-test/branch-13/base",
		Suffix:       "-2",
		Selector:     "team=your-team",
	},
	{
		Name:         "branch-15/target",
		TargetBranch: "integration-test/branch-15/target",
		BaseBranch:   "integration-test/branch-15/base",
	},
	{
		Name:                       "branch-16/target",
		TargetBranch:               "integration-test/branch-16/target",
		BaseBranch:                 "integration-test/branch-16/base",
		RenderMethod:               "repo-server-api",
		ArgocdConfigDir:            "plugin-test",
		CreateCluster:              "true",
		WatchIfNoWatchPatternFound: "false",
	},
	// Tests the app-of-apps pattern with the repo-server-api render method.
	// A single root Application renders child Application YAMLs, which are
	// discovered recursively (BFS) and each rendered independently.
	{
		Name:              "branch-17/target-1",
		TargetBranch:      "integration-test/branch-17/target",
		BaseBranch:        "integration-test/branch-17/base",
		Suffix:            "-1",
		RenderMethod:      "repo-server-api",
		FileRegex:         "examples/app-of-apps/root-app\\.yaml",
		TraverseAppOfApps: "true",
	},
	// Same as branch-17/target but watches the entire examples/app-of-apps folder
	// instead of only the root-app.yaml file. This exercises the watch pattern
	// against all files under the folder (app YAMLs, configmaps, etc.).
	{
		Name:              "branch-17/target-2",
		TargetBranch:      "integration-test/branch-17/target",
		BaseBranch:        "integration-test/branch-17/base",
		Suffix:            "-2",
		RenderMethod:      "repo-server-api",
		FileRegex:         "examples/app-of-apps/.*",
		TraverseAppOfApps: "true",
	},
	// Regression test for a single-source local Helm chart whose helm.valueFiles
	// reference a file OUTSIDE the chart directory via a repo-root-absolute path
	// (/examples/out-of-chart-values/env/values.yaml). With repo-server-api the
	// tool must stream the whole branch folder so the out-of-chart value file is
	// reachable; otherwise the render fails with "no such file or directory".
	{
		Name:                       "branch-18/target",
		TargetBranch:               "integration-test/branch-18/target",
		BaseBranch:                 "integration-test/branch-18/base",
		RenderMethod:               "repo-server-api",
		FileRegex:                  "examples/out-of-chart-values/.*",
		WatchIfNoWatchPatternFound: "false",
	},
	// Regression test for global Kustomize build options in repo-server-api mode.
	// The Kustomization loads a resource outside its application directory, which
	// requires kustomize.buildOptions=--load-restrictor LoadRestrictionsNone.
	// This test also covers resource ownership across Application sections:
	// duplicate cluster-scoped resources in one Application, a resource genuinely
	// moved from one Application to another, and an unchanged resource that must
	// remain associated with its original Application without producing a diff.
	{
		Name:                       "branch-19/target",
		TargetBranch:               "integration-test/branch-19/target",
		BaseBranch:                 "integration-test/branch-19/base",
		RenderMethod:               "repo-server-api",
		ArgocdConfigDir:            "kustomize-build-options",
		FileRegex:                  "examples/(kustomize-build-options|resource-application-boundary|cluster-rbac-repro)/.*",
		WatchIfNoWatchPatternFound: "false",
	},
	// Regression test for kind-level .Capabilities.APIVersions entries in
	// repo-server-api mode. The chart gates a ServiceMonitor on
	// "monitoring.coreos.com/v1/ServiceMonitor", which Argo CD includes next to
	// the group version. The target enables it, so the diff must show it added.
	{
		Name:                       "branch-21/target",
		TargetBranch:               "integration-test/branch-21/target",
		BaseBranch:                 "integration-test/branch-21/base",
		RenderMethod:               "repo-server-api",
		ArgocdConfigDir:            "with-servicemonitor-crd-no-cluster-roles",
		FileRegex:                  "examples/kind-level-capabilities/.*",
		WatchIfNoWatchPatternFound: "false",
	},
	// Tests --ignore-array-order. The target branch reorders `env`, `volumes` and `args`
	// of a Deployment and changes the value of one env var.
	// target-1: without the option, all reorderings show up in the diff.
	// target-2: with the option, only the env value change and the `args` reorder
	// (not covered by the JSONPaths) remain.
	// The test data lives in the quangkhainguyen/extended-argocd-diff-preview fork.
	{
		Name:                       "branch-22/target-1",
		TargetBranch:               "integration-test/branch-22/target",
		BaseBranch:                 "integration-test/branch-22/base",
		Suffix:                     "-1",
		GitHubRepo:                 "quangkhainguyen/extended-argocd-diff-preview",
		FileRegex:                  "examples/ignore-array-order/.*",
		WatchIfNoWatchPatternFound: "false",
	},
	{
		Name:                       "branch-22/target-2",
		TargetBranch:               "integration-test/branch-22/target",
		BaseBranch:                 "integration-test/branch-22/base",
		Suffix:                     "-2",
		GitHubRepo:                 "quangkhainguyen/extended-argocd-diff-preview",
		FileRegex:                  "examples/ignore-array-order/.*",
		WatchIfNoWatchPatternFound: "false",
		IgnoreArrayOrder:           ".spec.template.spec.containers[*].env,.spec.template.spec.volumes",
	},
	// This test verifies that disabling cluster roles without using the API fails.
	// When createClusterRoles: false is set but --render-method=cli is used,
	// the tool should fail because it can't access cluster resources via CLI.
	// NOTE: This test MUST create a new cluster because the role changes only take
	// effect when ArgoCD is installed during cluster creation.
	// NOTE: RenderMethod is explicitly set to "cli" to override the global flag,
	// because this test specifically tests the failure case without the API.
	{
		Name:                "branch-1/target-no-cluster-roles",
		TargetBranch:        "integration-test/branch-1/target",
		BaseBranch:          "integration-test/branch-1/base",
		Suffix:              "-no-cluster-roles",
		DisableClusterRoles: "true",
		CreateCluster:       "true",
		RenderMethod:        "cli",
		ExpectFailure:       true,
	},
	// Test that an invalid auth token causes the tool to fail.
	// This tests the token authentication path instead of username/password login.
	{
		Name:                       "branch-1/target-invalid-token",
		TargetBranch:               "integration-test/branch-1/target",
		BaseBranch:                 "integration-test/branch-1/base",
		Suffix:                     "-invalid-token",
		ArgocdAuthToken:            "abc",
		FilesChanged:               "examples/external-chart/nginx.yaml",
		ExpectFailure:              true,
		WatchIfNoWatchPatternFound: "false",
	},
}

// gitHubRepo returns the "owner/repo" the test branches are cloned from.
func gitHubRepo(tc TestCase) string {
	if tc.GitHubRepo != "" {
		return tc.GitHubRepo
	}
	return fmt.Sprintf("%s/%s", defaultGitHubOrg, defaultGitOpsRepo)
}

// effectiveRenderMethod returns the render mode that should be used for a test case.
// tc.RenderMethod takes highest precedence, then the global -render-method flag.
// Returns "" when the tool should use its own default (server-api).
func effectiveRenderMethod(tc TestCase) string {
	if tc.RenderMethod != "" {
		return tc.RenderMethod
	}
	return *renderMode
}

// isAPIMode reports whether the effective render mode uses the Argo CD API.
func isAPIMode(tc TestCase) bool {
	m := effectiveRenderMethod(tc)
	return m == "server-api" || m == "repo-server-api"
}

func effectiveArgocdConfigDir(tc TestCase) string {
	if isAPIMode(tc) && tc.ArgocdConfigDirAPIMode != "" {
		return tc.ArgocdConfigDirAPIMode
	}
	return tc.ArgocdConfigDir
}

func effectiveClusterConfig(tc TestCase) string {
	if argocdConfigDir := effectiveArgocdConfigDir(tc); argocdConfigDir != "" {
		return argocdConfigDir
	}
	if tc.DisableClusterRoles == "true" || isAPIMode(tc) {
		return "no-cluster-roles"
	}
	return "default"
}

// timePattern matches timing information in output that varies between runs
// Matches patterns like "1m10s]", "24s]", "110s]"
var timePattern = regexp.MustCompile(`\d+m?\d*s\]`)

// normalizeOutput removes timing information that varies between runs
func normalizeOutput(s string) string {
	return timePattern.ReplaceAllString(s, "Xs]")
}

// TestIntegration runs all integration tests
func TestIntegration(t *testing.T) {
	cases := testCases
	if *localRepoServerFixtures {
		if *useDocker {
			t.Fatal("the repo-server fixture tests use the local Go binary")
		}
		cases = slices.DeleteFunc(slices.Clone(cases), func(tc TestCase) bool {
			return !tc.UseLocalFixtures || effectiveRenderMethod(tc) != "repo-server-api"
		})
		if len(cases) == 0 {
			t.Fatal("no repo-server-api integration cases with checked-in fixtures")
		}
	}

	// Ensure we're in the integration-test directory
	testDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get working directory: %v", err)
	}

	// Check if we're in the integration-test directory, if not, change to it
	if !strings.HasSuffix(testDir, "/integration-test") && !strings.HasSuffix(testDir, "\\integration-test") {
		testDir = filepath.Join(testDir, "integration-test")
		if err := os.Chdir(testDir); err != nil {
			t.Fatalf("Failed to change to integration-test directory: %v", err)
		}
	}

	// Build docker image if using docker mode
	if *useDocker {
		t.Log("Building Docker image...")
		if err := buildDockerImage(); err != nil {
			t.Fatalf("Failed to build Docker image: %v", err)
		}
	}

	if err := deleteKindCluster(); err != nil {
		t.Logf("Warning: failed to delete kind cluster: %v", err)
	}

	// Clean up cluster after all tests complete
	t.Cleanup(func() {
		t.Log("Cleaning up: deleting kind cluster...")
		if err := deleteKindCluster(); err != nil {
			t.Logf("Warning: failed to delete kind cluster: %v", err)
		}
	})

	// Keep the fixture cases in declaration order for repeatable runs.
	// The full suite still groups and shuffles cases to minimize cluster recreations.
	if !*localRepoServerFixtures {
		cases = orderTestCases(cases)
	}

	t.Logf("Running %d integration cases", len(cases))

	// Track how many tests since last cluster creation
	testsSinceClusterCreation := 0
	currentClusterConfig := ""

	// Run each test case
	for i, tc := range cases {
		// Determine if this test needs cluster roles disabled:
		// - DisableClusterRoles explicitly set, OR
		// - Effective render mode uses the API
		testNeedsRolesDisabled := tc.DisableClusterRoles == "true" || isAPIMode(tc)

		// Check current cluster state
		clusterExists := kindClusterExists()
		requiredClusterConfig := effectiveClusterConfig(tc)

		// Check for cluster configuration mismatch (only relevant if cluster exists).
		// An empty currentClusterConfig means this test process did not create the
		// existing cluster, so the Argo CD values are unknown and must not be reused.
		if clusterExists {
			clusterHasRoles := clusterHasArgocdClusterRoles()
			// Mismatch if: test wants roles disabled but cluster has them, OR
			//              test wants roles enabled but cluster doesn't have them
			rbacMismatch := testNeedsRolesDisabled == clusterHasRoles
			configMismatch := currentClusterConfig != requiredClusterConfig

			if rbacMismatch || configMismatch {
				reason := "RBAC configuration mismatch"
				if configMismatch {
					reason = fmt.Sprintf("Argo CD config mismatch: current=%s, required=%s", currentClusterConfig, requiredClusterConfig)
				}
				printToTTY(fmt.Sprintf("🔄 Deleting cluster due to %s...\n", reason))
				_ = deleteKindCluster()
				clusterExists = false
				currentClusterConfig = ""
			}
		}

		// Create cluster if: every 15th test, no cluster exists, or test explicitly requires it
		createCluster := testsSinceClusterCreation >= 15 || !clusterExists || tc.CreateCluster == "true"
		if createCluster {
			testsSinceClusterCreation = 0
			currentClusterConfig = requiredClusterConfig
		}

		// Print separator to TTY for visibility between test runs
		runMode := "go"
		if *useDocker {
			runMode = "docker"
		}
		printToTTY(fmt.Sprintf("\n\n========== 🧪 TEST %d/%d: %s (createCluster = %v, mode = %s) ==========\n\n", i+1, len(cases), tc.Name, createCluster, runMode))
		t.Run(tc.Name, func(t *testing.T) {
			runTestCase(t, tc, createCluster)
		})

		testsSinceClusterCreation++

		// Stop on first failure (fail fast)
		if t.Failed() {
			printToTTY("\n❌ Stopping test run due to failure\n")
			break
		}
	}
}

// kindClusterExists checks if the kind cluster exists
func kindClusterExists() bool {
	cmd := exec.Command("kind", "get", "clusters")
	output, err := cmd.Output()
	if err != nil {
		return false
	}
	// Check if our cluster name is in the list
	return slices.Contains(strings.Split(strings.TrimSpace(string(output)), "\n"), clusterName)
}

// clusterHasArgocdClusterRoles checks if the cluster has ArgoCD cluster roles installed.
// This is used to detect if the current cluster was installed with createClusterRoles enabled.
func clusterHasArgocdClusterRoles() bool {
	cmd := exec.Command("kubectl", "get", "clusterroles",
		"-l", "app.kubernetes.io/part-of=argocd",
		"--no-headers")
	output, err := cmd.Output()
	if err != nil {
		return false
	}
	return len(strings.TrimSpace(string(output))) > 0
}

// printToTTY prints directly to TTY for real-time visibility (bypasses Go test output capture)
func printToTTY(msg string) {
	if tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0); err == nil {
		_, _ = tty.WriteString(msg)
		_ = tty.Close()
	}
}

// orderTestCases groups and shuffles test cases to minimize cluster recreations.
// Tests are partitioned by RBAC configuration (roles-enabled vs roles-disabled),
// shuffled within each group, and then concatenated. Tests that explicitly require
// CreateCluster are placed at the front of each group so they overlap with the
// cluster creation that already happens at group boundaries.
func orderTestCases(cases []TestCase) []TestCase {
	var rolesEnabled, rolesDisabled []TestCase
	for _, tc := range cases {
		needsRolesDisabled := tc.DisableClusterRoles == "true" || isAPIMode(tc)
		if needsRolesDisabled {
			rolesDisabled = append(rolesDisabled, tc)
		} else {
			rolesEnabled = append(rolesEnabled, tc)
		}
	}

	// Shuffle each group independently
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	rng.Shuffle(len(rolesEnabled), func(i, j int) {
		rolesEnabled[i], rolesEnabled[j] = rolesEnabled[j], rolesEnabled[i]
	})
	rng.Shuffle(len(rolesDisabled), func(i, j int) {
		rolesDisabled[i], rolesDisabled[j] = rolesDisabled[j], rolesDisabled[i]
	})

	// Move CreateCluster tests to the front of each group
	sortCreateClusterFirst := func(group []TestCase) {
		slices.SortStableFunc(group, func(a, b TestCase) int {
			aCreate := a.CreateCluster == "true"
			bCreate := b.CreateCluster == "true"
			if aCreate && !bCreate {
				return -1
			}
			if !aCreate && bCreate {
				return 1
			}
			return 0
		})
	}
	sortCreateClusterFirst(rolesEnabled)
	sortCreateClusterFirst(rolesDisabled)

	// Concatenate: roles-enabled first, then roles-disabled
	result := make([]TestCase, 0, len(cases))
	result = append(result, rolesEnabled...)
	result = append(result, rolesDisabled...)
	return result
}

// deleteKindCluster deletes the kind cluster used for testing
func deleteKindCluster() error {
	cmd := exec.Command("kind", "delete", "cluster", "--name", clusterName)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// runTestCase executes a single test case
// createCluster indicates whether this test should create a new cluster (true for first test)
// Both Go binary and Docker use the same isolated run directory so neither mode
// accidentally depends on files from the repository root.
func runTestCase(t *testing.T, tc TestCase, createCluster bool) {
	// Force cluster creation if the test case requires it (e.g., for testing role changes)
	if tc.CreateCluster == "true" {
		createCluster = true
	}

	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("Failed to get repo root: %v", err)
	}
	runDirs := newRunDirs(repoRoot)

	// Clean up from previous runs
	cleanup(runDirs.Root)
	if err := os.MkdirAll(runDirs.Root, 0755); err != nil {
		t.Fatalf("Failed to create run dir: %v", err)
	}
	if err := copyDir(filepath.Join(repoRoot, "integration-test", "secrets"), runDirs.Secrets); err != nil {
		t.Fatalf("Failed to copy secrets fixture: %v", err)
	}
	if err := os.MkdirAll(runDirs.Temp, 0755); err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	if err := copyDir(filepath.Join(repoRoot, "kind-config"), runDirs.KindConfig); err != nil {
		t.Fatalf("Failed to copy kind config: %v", err)
	}

	if !tc.UseLocalFixtures {
		if err := cloneBranch(gitHubRepo(tc), tc.BaseBranch, runDirs.BaseBranch); err != nil {
			t.Fatalf("Failed to clone base branch: %v", err)
		}
		if err := cloneBranch(gitHubRepo(tc), tc.TargetBranch, runDirs.TargetBranch); err != nil {
			t.Fatalf("Failed to clone target branch: %v", err)
		}
	} else {
		fixtures := filepath.Join("fixture", getBranchDir(tc))
		base := filepath.Join(fixtures, "base")
		for _, dst := range []string{runDirs.BaseBranch, runDirs.TargetBranch} {
			if err := copyDir(base, dst); err != nil {
				t.Fatalf("Failed to copy base fixture: %v", err)
			}
		}
		if err := copyDir(filepath.Join(fixtures, "target"), runDirs.TargetBranch); err != nil {
			t.Fatalf("Failed to overlay target fixture: %v", err)
		}
	}

	// Run the tool
	var runErr error
	if *useDocker {
		runErr = runWithDocker(tc, createCluster, runDirs)
	} else {
		runErr = runWithGoBinary(tc, createCluster, runDirs, repoRoot)
	}

	// Handle expected failures
	if tc.ExpectFailure {
		if runErr != nil {
			t.Logf("Test failed as expected: %v", runErr)
			return // Success - we expected it to fail
		}
		t.Fatalf("Expected test to fail, but it succeeded")
	}

	if runErr != nil {
		t.Fatalf("Failed to run tool: %v", runErr)
	}

	// Check if output files were created (at repo root)
	mdPath := filepath.Join(runDirs.Output, "diff.md")
	htmlPath := filepath.Join(runDirs.Output, "diff.html")

	if _, err := os.Stat(mdPath); os.IsNotExist(err) {
		t.Fatalf("Tool completed but did not create output file: %s (this may indicate the tool exited early without generating output)", mdPath)
	}
	if _, err := os.Stat(htmlPath); os.IsNotExist(err) {
		t.Fatalf("Tool completed but did not create output file: %s (this may indicate the tool exited early without generating output)", htmlPath)
	}

	// Compare outputs
	expectedDir := getExpectedDir(tc)
	compareOutput(t, tc, expectedDir, runDirs.Output)
}

func newRunDirs(repoRoot string) RunDirs {
	root := filepath.Join(repoRoot, "integration-test", "temp", "integration-run")
	return RunDirs{
		Root:         root,
		BaseBranch:   filepath.Join(root, "base-branch"),
		TargetBranch: filepath.Join(root, "target-branch"),
		Output:       filepath.Join(root, "output"),
		Secrets:      filepath.Join(root, "secrets"),
		Temp:         filepath.Join(root, "temp"),
		KindConfig:   filepath.Join(root, "kind-config"),
	}
}

// cleanup removes directories from previous test runs
func cleanup(dirs ...string) {
	for _, dir := range dirs {
		_ = os.RemoveAll(dir)
	}
}

// cloneBranch clones a specific branch from the repository
func cloneBranch(repo, branch, targetDir string) error {
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}

	repoURL := fmt.Sprintf("https://github.com/%s.git", repo)

	// Clone with depth=1, with retries for transient network errors
	maxAttempts := 3
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		cmd := exec.Command("git", "clone", repoURL, "--depth=1", "--branch", branch, "repo")
		cmd.Dir = targetDir
		output, err := cmd.CombinedOutput()
		if err == nil {
			break // Success
		}
		lastErr = fmt.Errorf("git clone failed: %w\nOutput: %s", err, output)
		if attempt < maxAttempts {
			// Clean up failed clone attempt before retrying
			_ = os.RemoveAll(filepath.Join(targetDir, "repo"))
			time.Sleep(time.Duration(attempt) * 2 * time.Second) // Exponential backoff: 2s, 4s
			continue
		}
		return lastErr
	}

	// Copy contents up and clean up
	repoDir := filepath.Join(targetDir, "repo")

	// Copy all files from repo to targetDir
	entries, err := os.ReadDir(repoDir)
	if err != nil {
		return fmt.Errorf("failed to read repo dir: %w", err)
	}

	for _, entry := range entries {
		src := filepath.Join(repoDir, entry.Name())
		dst := filepath.Join(targetDir, entry.Name())

		if entry.Name() == ".git" {
			continue // Skip .git directory
		}

		if entry.IsDir() {
			if err := copyDir(src, dst); err != nil {
				return fmt.Errorf("failed to copy directory %s: %w", entry.Name(), err)
			}
		} else {
			if err := copyFile(src, dst); err != nil {
				return fmt.Errorf("failed to copy file %s: %w", entry.Name(), err)
			}
		}
	}

	// Remove the cloned repo directory
	_ = os.RemoveAll(repoDir)

	// Create .gitignore with "*"
	if err := os.WriteFile(filepath.Join(targetDir, ".gitignore"), []byte("*\n"), 0644); err != nil {
		return fmt.Errorf("failed to create .gitignore: %w", err)
	}

	return nil
}

// copyDir recursively copies a directory
func copyDir(src, dst string) error {
	if err := os.MkdirAll(dst, 0755); err != nil {
		return err
	}

	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		srcPath := filepath.Join(src, entry.Name())
		dstPath := filepath.Join(dst, entry.Name())

		if entry.IsDir() {
			if err := copyDir(srcPath, dstPath); err != nil {
				return err
			}
		} else {
			if err := copyFile(srcPath, dstPath); err != nil {
				return err
			}
		}
	}

	return nil
}

// copyFile copies a single file
func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0644)
}

// buildDockerImage builds the Docker image
func buildDockerImage() error {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		return fmt.Errorf("failed to get repo root: %w", err)
	}
	cmd := exec.Command("docker", "build", "-f", "Dockerfile", "-t", *dockerImage, ".")
	cmd.Dir = repoRoot
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker build failed: %w\nDocker build output:\n%s", err, output)
	}
	return nil
}

// runWithGoBinary executes the test using the Go binary
// Runs from a subdirectory so the binary does not accidentally depend on
// ./argocd-config from the repository root. Tests that need custom Argo CD
// values pass --argocd-config-dir explicitly.
func runWithGoBinary(tc TestCase, createCluster bool, runDirs RunDirs, repoRoot string) error {
	args := buildArgs(tc, createCluster, runDirs, repoRoot)

	// Binary path is relative to repo root
	absBinaryPath := filepath.Join(repoRoot, *binaryPath)

	cmd := exec.Command(absBinaryPath, args...)
	cmd.Dir = runDirs.Root

	// Try to get TTY for real-time output (Go test captures stdout/stderr)
	if tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0); err == nil {
		cmd.Stdout = tty
		cmd.Stderr = tty
		defer func() { _ = tty.Close() }()
	} else {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}

	return cmd.Run()
}

// getDockerAPIVersion detects if Docker client is too new for server
// and returns the maximum supported API version, or empty string if not needed
func getDockerAPIVersion() string {
	// First check if DOCKER_API_VERSION is already set in the environment
	if version := os.Getenv("DOCKER_API_VERSION"); version != "" {
		return version
	}

	cmd := exec.Command("docker", "version")
	// Use CombinedOutput to capture both stdout and stderr
	// Note: This command may fail with non-zero exit code when API versions mismatch,
	// but the error message still contains the maximum supported version
	output, _ := cmd.CombinedOutput()

	// Look for "Maximum supported API version is X.XX" in output
	re := regexp.MustCompile(`Maximum supported API version is ([0-9.]+)`)
	matches := re.FindStringSubmatch(string(output))
	if len(matches) >= 2 {
		return matches[1]
	}
	return ""
}

// runWithDocker executes the test using Docker
// Mounts volumes from repo root directory
func runWithDocker(tc TestCase, createCluster bool, runDirs RunDirs) error {
	// Remove any existing container (ignore error - container may not exist)
	_ = exec.Command("docker", "rm", "-f", "argocd-diff-preview").Run()

	// Get repo root (parent of integration-test/) for volume mounts
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		return fmt.Errorf("failed to get repo root: %w", err)
	}

	// Get home directory for .kube mount
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}

	// Detect Docker API version mismatch
	dockerAPIVersion := getDockerAPIVersion()

	args := []string{
		"run",
		"--network=host",
		"--name=argocd-diff-preview",
		"-v", fmt.Sprintf("%s/.kube:/root/.kube", homeDir),
		"-v", "/var/run/docker.sock:/var/run/docker.sock",
		"-v", fmt.Sprintf("%s:/base-branch", runDirs.BaseBranch),
		"-v", fmt.Sprintf("%s:/target-branch", runDirs.TargetBranch),
		"-v", fmt.Sprintf("%s:/output", runDirs.Output),
		"-v", fmt.Sprintf("%s:/secrets", runDirs.Secrets),
		"-v", fmt.Sprintf("%s:/temp", runDirs.Temp),
		"-v", fmt.Sprintf("%s:/kind-config", runDirs.KindConfig),
	}

	// When using a custom ArgoCD config directory, mount the entire directory.
	// Otherwise, when using API mode or DisableClusterRoles is set, mount only the values.yaml file
	// (which sets createClusterRoles: false) into the default argocd-config path in the container.
	if argocdConfigDir := effectiveArgocdConfigDir(tc); argocdConfigDir != "" {
		args = append(args, "-v", fmt.Sprintf("%s/integration-test/%s:/argocd-config", repoRoot, argocdConfigDir))
	} else if tc.DisableClusterRoles == "true" || isAPIMode(tc) {
		args = append(args, "-v", fmt.Sprintf("%s/integration-test/no-cluster-roles/values.yaml:/argocd-config/values.yaml", repoRoot))
	}

	// Pass Docker API version if needed (when client is newer than server)
	if dockerAPIVersion != "" {
		args = append(args, "-e", fmt.Sprintf("DOCKER_API_VERSION=%s", dockerAPIVersion))
	}

	// Add environment variables
	args = append(args, "-e", fmt.Sprintf("BASE_BRANCH=%s", tc.BaseBranch))
	args = append(args, "-e", fmt.Sprintf("TARGET_BRANCH=%s", tc.TargetBranch))
	if tc.RepoRegex != "" {
		args = append(args, "-e", fmt.Sprintf("REPO_REGEX=%s", tc.RepoRegex))
	} else {
		args = append(args, "-e", fmt.Sprintf("REPO=%s", gitHubRepo(tc)))
	}
	args = append(args, "-e", fmt.Sprintf("TIMEOUT=%s", defaultTimeout))
	args = append(args, "-e", fmt.Sprintf("LINE_COUNT=%s", getLineCount(tc)))
	args = append(args, "-e", fmt.Sprintf("MAX_DIFF_LENGTH=%s", getMaxDiffLength(tc)))
	args = append(args, "-e", fmt.Sprintf("TITLE=%s", getTitle(tc)))
	args = append(args, "-e", fmt.Sprintf("ARGOCD_NAMESPACE=%s", argocdNamespace))
	args = append(args, "-e", "DISABLE_CLIENT_THROTTLING=true")

	if tc.FileRegex != "" {
		args = append(args, "-e", fmt.Sprintf("FILE_REGEX=%s", tc.FileRegex))
	}
	if tc.DiffIgnore != "" {
		args = append(args, "-e", fmt.Sprintf("DIFF_IGNORE=%s", tc.DiffIgnore))
	}
	if tc.FilesChanged != "" {
		args = append(args, "-e", fmt.Sprintf("FILES_CHANGED=%s", tc.FilesChanged))
	}
	if tc.Selector != "" {
		args = append(args, "-e", fmt.Sprintf("SELECTOR=%s", tc.Selector))
	}
	if tc.WatchIfNoWatchPatternFound != "" {
		args = append(args, "-e", fmt.Sprintf("WATCH_IF_NO_WATCH_PATTERN_FOUND=%s", tc.WatchIfNoWatchPatternFound))
	}
	if tc.AutoDetectFilesChanged != "" {
		args = append(args, "-e", fmt.Sprintf("AUTO_DETECT_FILES_CHANGED=%s", tc.AutoDetectFilesChanged))
	}
	if tc.IgnoreInvalidWatchPattern != "" {
		args = append(args, "-e", fmt.Sprintf("IGNORE_INVALID_WATCH_PATTERN=%s", tc.IgnoreInvalidWatchPattern))
	}
	if tc.HideDeletedAppDiff != "" {
		args = append(args, "-e", fmt.Sprintf("HIDE_DELETED_APP_DIFF=%s", tc.HideDeletedAppDiff))
	}
	if tc.IgnoreResources != "" {
		args = append(args, "-e", fmt.Sprintf("IGNORE_RESOURCES=%s", tc.IgnoreResources))
	}
	if tc.IgnoreArrayOrder != "" {
		args = append(args, "-e", fmt.Sprintf("IGNORE_ARRAY_ORDER=%s", tc.IgnoreArrayOrder))
	}
	if tc.KindOptions != "" {
		args = append(args, "-e", fmt.Sprintf("KIND_OPTIONS=%s", tc.KindOptions))
	}
	if m := effectiveRenderMethod(tc); m != "" {
		args = append(args, "-e", fmt.Sprintf("RENDER_METHOD=%s", m))
	}

	// Set CREATE_CLUSTER based on the createCluster parameter (overrides tc.CreateCluster)
	args = append(args, "-e", fmt.Sprintf("CREATE_CLUSTER=%t", createCluster))

	// Keep cluster alive unless test expects failure (cluster may be in broken state)
	if !tc.ExpectFailure {
		args = append(args, "-e", "KEEP_CLUSTER_ALIVE=true")
	}

	if tc.ArgocdLoginOptions != "" {
		args = append(args, "-e", fmt.Sprintf("ARGOCD_LOGIN_OPTIONS=%s", tc.ArgocdLoginOptions))
	}

	if tc.ArgocdAuthToken != "" {
		args = append(args, "-e", fmt.Sprintf("ARGOCD_AUTH_TOKEN=%s", tc.ArgocdAuthToken))
	}

	if tc.ArgocdUIURL != "" {
		args = append(args, "-e", fmt.Sprintf("ARGOCD_UI_URL=%s", tc.ArgocdUIURL))
	}

	if tc.TraverseAppOfApps == "true" {
		args = append(args, "-e", "TRAVERSE_APP_OF_APPS=true")
	}

	if tc.IncludeHelmHooks == "true" {
		args = append(args, "-e", "INCLUDE_HELM_HOOKS=true")
	}

	// Add image (no additional args needed - all config is via env vars)
	args = append(args, *dockerImage)

	cmd := exec.Command("docker", args...)
	cmd.Dir = runDirs.Root

	// Try to get TTY for real-time output (Go test captures stdout/stderr)
	if tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0); err == nil {
		cmd.Stdout = tty
		cmd.Stderr = tty
		defer func() { _ = tty.Close() }()
	} else {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}

	return cmd.Run()
}

// buildArgs constructs command line arguments for the Go binary.
// The binary runs from runDirs.Root, so default branch and output folders are
// resolved relative to that isolated integration workspace.
func buildArgs(tc TestCase, createCluster bool, runDirs RunDirs, repoRoot string) []string {
	args := []string{
		"--base-branch", tc.BaseBranch,
		"--target-branch", tc.TargetBranch,
		"--argocd-namespace", argocdNamespace,
		"--timeout", defaultTimeout,
		"--line-count", getLineCount(tc),
		"--max-diff-length", getMaxDiffLength(tc),
		"--title", getTitle(tc),
		"--keep-cluster-alive",
		"--disable-client-throttling",
	}
	if *localRepoServerFixtures {
		args = append(args, "--argocd-chart-version", fixtureChartVersion)
	}
	if tc.RepoRegex != "" {
		args = append(args, "--repo-regex", tc.RepoRegex)
	} else {
		args = append(args, "--repo", gitHubRepo(tc))
	}

	// Don't keep cluster alive for tests that expect failure (cluster may be in broken state)
	if !tc.ExpectFailure {
		args = append(args, "--keep-cluster-alive")
	}

	if *debug {
		args = append(args, "--debug")
	}

	if tc.FileRegex != "" {
		args = append(args, "--file-regex", tc.FileRegex)
	}
	if tc.DiffIgnore != "" {
		args = append(args, "--diff-ignore", tc.DiffIgnore)
	}
	if tc.FilesChanged != "" {
		args = append(args, "--files-changed", tc.FilesChanged)
	}
	if tc.Selector != "" {
		args = append(args, "--selector", tc.Selector)
	}
	if tc.WatchIfNoWatchPatternFound == "false" {
		args = append(args, "--watch-if-no-watch-pattern-found=false")
	}
	if tc.AutoDetectFilesChanged == "false" {
		args = append(args, "--auto-detect-files-changed=false")
	}
	if tc.IgnoreInvalidWatchPattern == "true" {
		args = append(args, "--ignore-invalid-watch-pattern")
	}
	if tc.HideDeletedAppDiff == "true" {
		args = append(args, "--hide-deleted-app-diff")
	}
	if tc.IgnoreResources != "" {
		args = append(args, "--ignore-resources", tc.IgnoreResources)
	}
	if tc.IgnoreArrayOrder != "" {
		args = append(args, "--ignore-array-order", tc.IgnoreArrayOrder)
	}
	if tc.KindOptions != "" {
		args = append(args, "--kind-options", tc.KindOptions)
	}
	if m := effectiveRenderMethod(tc); m != "" {
		args = append(args, "--render-method", m)
	}

	// Set --create-cluster based on the createCluster parameter (overrides tc.CreateCluster)
	args = append(args, fmt.Sprintf("--create-cluster=%t", createCluster))

	if tc.ArgocdLoginOptions != "" {
		args = append(args, "--argocd-login-options", tc.ArgocdLoginOptions)
	}

	if tc.ArgocdAuthToken != "" {
		args = append(args, "--argocd-auth-token", tc.ArgocdAuthToken)
	}

	if tc.ArgocdUIURL != "" {
		args = append(args, "--argocd-ui-url", tc.ArgocdUIURL)
	}

	if tc.TraverseAppOfApps == "true" {
		args = append(args, "--traverse-app-of-apps")
	}

	if tc.IncludeHelmHooks == "true" {
		args = append(args, "--include-helm-hooks")
	}

	// When the test requires cluster roles to be disabled (API mode or DisableClusterRoles flag),
	// pass --argocd-config-dir pointing at the no-cluster-roles directory (createClusterRoles: false).
	// If ArgocdConfigDir is explicitly set, use that directory instead.
	// This avoids mutating the shared argocd-config/values.yaml on disk.
	if argocdConfigDir := effectiveArgocdConfigDir(tc); argocdConfigDir != "" {
		args = append(args, "--argocd-config-dir", filepath.Join(repoRoot, "integration-test", argocdConfigDir))
	} else if tc.DisableClusterRoles == "true" || isAPIMode(tc) {
		args = append(args, "--argocd-config-dir", filepath.Join(repoRoot, "integration-test", "no-cluster-roles"))
	}

	return args
}

// getLineCount returns the line count for a test case
func getLineCount(tc TestCase) string {
	if tc.LineCount != "" {
		return tc.LineCount
	}
	return defaultLineCount
}

// getTitle returns the title for a test case
func getTitle(tc TestCase) string {
	if tc.Title != "" {
		return tc.Title
	}
	return defaultTitle
}

// getMaxDiffLength returns the max diff length for a test case
func getMaxDiffLength(tc TestCase) string {
	if tc.MaxDiffLength != "" {
		return tc.MaxDiffLength
	}
	return defaultMaxDiffLen
}

func getBranchDir(tc TestCase) string {
	// Extract branch name from target branch (e.g., "integration-test/branch-1/target" -> "branch-1")
	return strings.Split(tc.TargetBranch, "/")[1]
}

// getExpectedDir returns the directory containing expected output files.
func getExpectedDir(tc TestCase) string {
	if tc.UseLocalFixtures {
		return filepath.Join("expected", getBranchDir(tc)+tc.Suffix)
	}
	return filepath.Join(getBranchDir(tc), "target"+tc.Suffix)
}

// compareOutput compares actual output with expected output
func compareOutput(t *testing.T, tc TestCase, expectedDir, outputDir string) {
	// Read and normalize actual outputs
	actualMD, err := os.ReadFile(filepath.Join(outputDir, "diff.md"))
	if err != nil {
		t.Fatalf("Failed to read actual diff.md: %v", err)
	}
	actualHTML, err := os.ReadFile(filepath.Join(outputDir, "diff.html"))
	if err != nil {
		t.Fatalf("Failed to read actual diff.html: %v", err)
	}

	// Normalize timing information
	normalizedMD := normalizeOutput(string(actualMD))
	normalizedHTML := normalizeOutput(string(actualHTML))

	expectedMDPath := filepath.Join(expectedDir, "output.md")
	expectedHTMLPath := filepath.Join(expectedDir, "output.html")

	if *update {
		// Update mode: write actual output to expected files
		if err := os.MkdirAll(expectedDir, 0755); err != nil {
			t.Fatalf("Failed to create expected directory: %v", err)
		}
		if err := os.WriteFile(expectedMDPath, []byte(normalizedMD), 0644); err != nil {
			t.Fatalf("Failed to write expected MD: %v", err)
		}
		if err := os.WriteFile(expectedHTMLPath, []byte(normalizedHTML), 0644); err != nil {
			t.Fatalf("Failed to write expected HTML: %v", err)
		}
		t.Logf("Updated expected files for %s", tc.Name)
		return
	}

	// Compare mode: check actual against expected
	expectedMD, err := os.ReadFile(expectedMDPath)
	if err != nil {
		t.Fatalf("Failed to read expected diff.md: %v", err)
	}
	expectedHTML, err := os.ReadFile(expectedHTMLPath)
	if err != nil {
		t.Fatalf("Failed to read expected diff.html: %v", err)
	}

	// Compare MD
	if normalizedMD != string(expectedMD) {
		t.Errorf("Markdown output mismatch for %s\n", tc.Name)
		showDiff(t, "diff.md", string(expectedMD), normalizedMD)
	}

	// Compare HTML
	if normalizedHTML != string(expectedHTML) {
		t.Errorf("HTML output mismatch for %s\n", tc.Name)
		showDiff(t, "diff.html", string(expectedHTML), normalizedHTML)
	}

	if normalizedMD == string(expectedMD) && normalizedHTML == string(expectedHTML) {
		t.Logf("Test passed: %s", tc.Name)
	}
}

// showDiff displays a simple diff between expected and actual content
func showDiff(t *testing.T, filename, expected, actual string) {
	// Write to temp files and use diff command for better output
	tmpExpected, err := os.CreateTemp("", "expected-*")
	if err != nil {
		t.Logf("Expected:\n%s", expected)
		t.Logf("Actual:\n%s", actual)
		return
	}
	defer func() { _ = os.Remove(tmpExpected.Name()) }()

	tmpActual, err := os.CreateTemp("", "actual-*")
	if err != nil {
		t.Logf("Expected:\n%s", expected)
		t.Logf("Actual:\n%s", actual)
		return
	}
	defer func() { _ = os.Remove(tmpActual.Name()) }()

	_, _ = tmpExpected.WriteString(expected)
	_, _ = tmpActual.WriteString(actual)
	_ = tmpExpected.Close()
	_ = tmpActual.Close()

	cmd := exec.Command("diff", "-u", tmpExpected.Name(), tmpActual.Name())
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	_ = cmd.Run() // Ignore error - diff returns non-zero when files differ

	t.Logf("Diff for %s:\n%s", filename, out.String())
}

// TestSingleCase allows running a single test case by name
// Usage: TEST_CASE="branch-1/target-1" go test -run TestSingleCase ./...
// Reuses existing cluster if one exists, unless -create-cluster flag is set
func TestSingleCase(t *testing.T) {
	caseName := os.Getenv("TEST_CASE")
	if caseName == "" {
		t.Skip("TEST_CASE environment variable not set")
	}

	// Delete existing cluster if -create-cluster flag is set
	if *createCluster {
		t.Log("Flag -create-cluster set, deleting existing cluster if any...")
		_ = deleteKindCluster()
	}

	// Check if cluster already exists
	clusterExists := kindClusterExists()
	if clusterExists {
		t.Log("Using existing kind cluster 'argocd-diff-preview'")
	} else {
		t.Log("No existing cluster found, will create a new one")
	}

	// Only clean up cluster if we created it (i.e., it didn't exist before)
	t.Cleanup(func() {
		if !clusterExists {
			t.Log("Cleaning up: deleting kind cluster...")
			if err := deleteKindCluster(); err != nil {
				t.Logf("Warning: failed to delete kind cluster: %v", err)
			}
		} else {
			t.Log("Keeping existing cluster alive")
		}
	})

	for _, tc := range testCases {
		if tc.Name == caseName {
			// Create cluster only if one doesn't already exist
			runTestCase(t, tc, !clusterExists)
			return
		}
	}

	t.Fatalf("Test case not found: %s", caseName)
}
