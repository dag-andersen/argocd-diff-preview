package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dag-andersen/argocd-diff-preview/pkg/argoapplication"
	"github.com/dag-andersen/argocd-diff-preview/pkg/extract"
	"github.com/dag-andersen/argocd-diff-preview/pkg/git"
	"github.com/dag-andersen/argocd-diff-preview/pkg/repository"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMetadataNoApplicationsRun(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "enabled"}[enabled], func(t *testing.T) {
			t.Chdir(t.TempDir())
			for _, dir := range []string{"base-branch", "target-branch"} {
				require.NoError(t, os.Mkdir(dir, 0755))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "apps.yaml"), []byte(`apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: ignored
  annotations: {argocd-diff-preview/render: never}
spec: {project: original}
---
apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata:
  name: unexpanded
  namespace: team-argocd
  annotations: {argocd-diff-preview/render: never}
spec:
  template:
    spec: {project: original}
`), 0644))
			}
			cfg := &Config{BaseBranch: "main", TargetBranch: "feature", RepoSelector: repository.Selector{Repo: "example/repo"}, OutputFolder: "output", OutputAppMetadata: enabled}
			require.NoError(t, run(cfg), "must exit without creating or logging into a cluster")
			content, err := os.ReadFile("output/applications.json")
			if !enabled {
				require.True(t, os.IsNotExist(err))
				return
			}
			require.NoError(t, err)
			var report applicationMetadataReport
			require.NoError(t, json.Unmarshal(content, &report))
			assert.Equal(t, 1, report.SchemaVersion)
			require.Len(t, report.Applications, 2)
			require.Len(t, report.SkippedApplicationSets, 2)
			for _, app := range report.Applications {
				assert.Equal(t, "skipped", app.Status)
				assert.Nil(t, app.Namespace)
				assert.Nil(t, app.DiffID)
				assert.Nil(t, app.ApplicationSet)
				assert.Equal(t, "original", *app.Project)
			}
			for _, appSet := range report.SkippedApplicationSets {
				assert.Equal(t, "team-argocd", *appSet.Namespace)
			}
			assert.Nil(t, report.Branches[git.Base].CommitSHA)
			assert.NotContains(t, string(content), "annotations")
			assert.NotContains(t, string(content), "spec")
		})
	}
}

func TestMetadataReportEmptyAndDeterministic(t *testing.T) {
	t.Chdir(t.TempDir())
	cfg := &Config{OutputAppMetadata: true, OutputFolder: "output"}
	base, target := git.NewBranch("main", git.Base), git.NewBranch("feature", git.Target)
	selection := &argoapplication.ArgoSelection{}
	require.NoError(t, writeApplicationMetadata(cfg, base, target, selection, selection, nil, nil))
	content, err := os.ReadFile("output/applications.json")
	require.NoError(t, err)
	assert.Contains(t, string(content), `"applications": []`)
	assert.Contains(t, string(content), `"skippedApplicationSets": []`)

	path := "apps.yaml"
	apps := []extract.ExtractedApp{
		{Id: "same-name-2", SourcePath: path, Branch: git.Target, Metadata: &argoapplication.ApplicationMetadata{ResourceIdentity: argoapplication.ResourceIdentity{Name: "same-name"}, SourcePath: &path}},
		{Id: "same-name-1", SourcePath: path, Branch: git.Target, Metadata: &argoapplication.ApplicationMetadata{ResourceIdentity: argoapplication.ResourceIdentity{Name: "same-name"}, SourcePath: &path}},
	}
	require.NoError(t, writeApplicationMetadata(cfg, base, target, selection, selection, nil, apps))
	first, err := os.ReadFile("output/applications.json")
	require.NoError(t, err)
	apps[0], apps[1] = apps[1], apps[0]
	require.NoError(t, writeApplicationMetadata(cfg, base, target, selection, selection, nil, apps))
	second, err := os.ReadFile("output/applications.json")
	require.NoError(t, err)
	assert.Equal(t, string(first), string(second))
	var report applicationMetadataReport
	require.NoError(t, json.Unmarshal(first, &report))
	require.Len(t, report.Applications, 2)
	assert.Equal(t, "rendered", report.Applications[0].Status)
	assert.Equal(t, "same-name-1", *report.Applications[0].DiffID)
	assert.Equal(t, path, *report.Applications[0].DiffSourcePath)
}

func TestMetadataBranchUsesCheckoutSHAAndRedactsCredentials(t *testing.T) {
	t.Chdir(t.TempDir())
	repo, err := gogit.PlainInit("base-branch", false)
	require.NoError(t, err)
	wt, err := repo.Worktree()
	require.NoError(t, err)
	sha, err := wt.Commit("fixture", &gogit.CommitOptions{AllowEmptyCommits: true, Author: &object.Signature{Name: "Test", Email: "test@example.com", When: time.Unix(0, 0)}})
	require.NoError(t, err)
	_, err = repo.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{"https://user:password@example.com/org/repo.git?token=secret#payload"}})
	require.NoError(t, err)
	info := metadataForBranch(git.NewBranch("main", git.Base), &Config{})
	assert.Equal(t, "main", info.Ref)
	assert.Equal(t, sha.String(), *info.CommitSHA)
	assert.Equal(t, "https://example.com/org/repo.git", *info.Repository)
	for _, repoURL := range []string{"ssh://git@example.com/org/repo.git", "git@example.com:org/repo.git?secret=token", "org/repo"} {
		clean := metadataRepository(repoURL)
		require.NotNil(t, clean)
		assert.NotContains(t, *clean, "@")
		assert.NotContains(t, *clean, "?")
	}
}
