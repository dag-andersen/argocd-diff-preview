package reposerverextract

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/argoproj/argo-cd/v3/reposerver/apiclient"
	repocache "github.com/argoproj/argo-cd/v3/reposerver/cache"
	"github.com/argoproj/argo-cd/v3/reposerver/metrics"
	argorepo "github.com/argoproj/argo-cd/v3/reposerver/repository"
	cacheutil "github.com/argoproj/argo-cd/v3/util/cache"
	argogit "github.com/argoproj/argo-cd/v3/util/git"
	"github.com/dag-andersen/argocd-diff-preview/pkg/argoapplication"
	"github.com/dag-andersen/argocd-diff-preview/pkg/git"
	"github.com/dag-andersen/argocd-diff-preview/pkg/reposerver"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Use the real repo server for both RPCs: the root streams from the preview
// checkout, but its SHA-pinned child must fetch the chart from Git.
func TestRenderAppOfApps_PinnedChildUsesPinnedChart(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is required by Argo CD to render the test chart")
	}

	t.Chdir(t.TempDir())
	branch := git.NewBranch("pr", git.Target)
	remote := t.TempDir()
	repoURL := (&url.URL{Scheme: "file", Path: remote}).String()
	const chart = "apiVersion: v2\nname: child\nversion: 0.1.0\n"
	const template = `apiVersion: v1
kind: ConfigMap
metadata:
  name: child-config
data:
  chart: %s
  setting: {{ .Values.setting | quote }}
`
	writeFixtureFile(t, remote, "chart/Chart.yaml", chart)
	writeFixtureFile(t, remote, "chart/templates/config.yaml", fmt.Sprintf(template, "pinned"))
	runFixtureGit(t, remote, "init", "-q", "-b", "main")
	runFixtureGit(t, remote, "add", "chart")
	runFixtureGit(t, remote, "commit", "-qm", "Promote child chart")
	pinnedSHA := runFixtureGit(t, remote, "rev-parse", "HEAD")

	runFixtureGit(t, remote, "switch", "-c", branch.Name)
	writeFixtureFile(t, remote, "chart/templates/config.yaml", fmt.Sprintf(template, "preview"))
	writeFixtureFile(t, remote, "children/child.yaml", fmt.Sprintf(`apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: child
spec:
  destination:
    namespace: default
  source:
    repoURL: %q
    path: chart
    targetRevision: %s
    helm:
      values: |
        setting: from-preview-parent
`, repoURL, pinnedSHA))
	runFixtureGit(t, remote, "add", "chart", "children")
	runFixtureGit(t, remote, "commit", "-qm", "Update child chart and parent settings on preview branch")
	runFixtureGit(t, ".", "clone", "-q", "-b", branch.Name, remote, branch.FolderName())

	root := makeApp(t, fmt.Sprintf(`apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: root
spec:
  destination:
    namespace: argocd
  source:
    repoURL: %q
    path: children
    targetRevision: main
`, repoURL))
	root.Branch = git.Target
	selector := testRepoSelector(t, repoURL)
	redirectRevisions := []string{"main", "HEAD"}
	patched, err := argoapplication.PatchApplication("argocd", root, branch, *selector, redirectRevisions)
	require.NoError(t, err)

	client := startFixtureRepoServer(t)
	branches := map[git.BranchType]*git.Branch{git.Target: branch}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, children, err := renderAppWithChildDiscovery(ctx, client, nil, *patched, branches, nil, nil, selector, "argocd", t.TempDir(), 0, "", nil, "", redirectRevisions)
	require.NoError(t, err)
	require.Len(t, children, 1)
	require.Equal(t, pinnedSHA, childSourceTargetRevision(t, *children[0].Yaml))

	manifests, _, err := renderAppWithChildDiscovery(ctx, client, nil, children[0], branches, nil, nil, selector, "argocd", t.TempDir(), 1, "", nil, "", redirectRevisions)
	require.NoError(t, err)
	require.Len(t, manifests, 1)
	require.Equal(t, "ConfigMap", manifests[0].GetKind())
	require.Equal(t, "child-config", manifests[0].GetName())
	data, _, err := unstructured.NestedStringMap(manifests[0].Object, "data")
	require.NoError(t, err)
	require.Equal(t, map[string]string{"chart": "pinned", "setting": "from-preview-parent"}, data)
}

func writeFixtureFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func runFixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	config := []string{"-c", "user.name=Diff Preview Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}
	cmd := exec.CommandContext(t.Context(), "git", append(config, args...)...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	return strings.TrimSpace(string(output))
}

func startFixtureRepoServer(t *testing.T) *reposerver.Client {
	t.Helper()
	// Argo CD's repo-server runs git-verify-wrapper.sh after every Git checkout
	// and fails the request if it is missing. The Argo CD image ships the real
	// script; an unsigned test commit only needs a stub that reports no signature.
	wrapperDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(wrapperDir, "git-verify-wrapper.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	const ttl = time.Minute
	cache := repocache.NewCache(cacheutil.NewCache(cacheutil.NewInMemoryCache(ttl)), ttl, ttl, time.Second)
	cacheDir := t.TempDir()
	service := argorepo.NewService(metrics.NewMetricsServer(), cache, argorepo.RepoServerInitConstants{
		MaxCombinedDirectoryManifestsSize: resource.MustParse("1Mi"),
		StreamedManifestMaxTarSize:        1 << 20,
		StreamedManifestMaxExtractedSize:  1 << 20,
	}, &argogit.NoopCredsStore{}, cacheDir)
	require.NoError(t, service.Init())
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := grpc.NewServer()
	apiclient.RegisterRepoServerServiceServer(server, service)
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.GracefulStop()
		err := <-serveErr
		if err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Errorf("serving Argo CD repo-server: %v", err)
		}
		// Argo CD removes checkout permissions when it releases the repo lock.
		// Restore them so TempDir can remove the repo-server cache.
		require.NoError(t, os.Chmod(cacheDir, 0o700))
		entries, err := os.ReadDir(cacheDir)
		require.NoError(t, err)
		for _, entry := range entries {
			if entry.IsDir() {
				require.NoError(t, os.Chmod(filepath.Join(cacheDir, entry.Name()), 0o700))
			}
		}
	})
	client := reposerver.NewClientWithAddress(listener.Addr().String(), true, false)
	t.Cleanup(client.Cleanup)
	return client
}
