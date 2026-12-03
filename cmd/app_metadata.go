package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dag-andersen/argocd-diff-preview/pkg/argoapplication"
	"github.com/dag-andersen/argocd-diff-preview/pkg/extract"
	"github.com/dag-andersen/argocd-diff-preview/pkg/git"
	"github.com/dag-andersen/argocd-diff-preview/pkg/utils"
	gogit "github.com/go-git/go-git/v5"
)

type metadataBranch struct {
	Ref        string  `json:"ref"`
	CommitSHA  *string `json:"commitSha"`
	Repository *string `json:"repository"`
}

type metadataRecord struct {
	Branch         git.BranchType `json:"branch"`
	Status         string         `json:"status"`
	DiffID         *string        `json:"diffId"`
	DiffSourcePath *string        `json:"diffSourcePath"`
	*argoapplication.ApplicationMetadata
}

type applicationMetadataReport struct {
	SchemaVersion          int                               `json:"schemaVersion"`
	Branches               map[git.BranchType]metadataBranch `json:"branches"`
	Applications           []metadataRecord                  `json:"applications"`
	SkippedApplicationSets []metadataRecord                  `json:"skippedApplicationSets"`
}

func writeApplicationMetadata(
	cfg *Config,
	baseBranch, targetBranch *git.Branch,
	baseApps, targetApps *argoapplication.ArgoSelection,
	baseManifests, targetManifests []extract.ExtractedApp,
) error {
	if !cfg.OutputAppMetadata {
		return nil
	}
	report := applicationMetadataReport{
		SchemaVersion: 1,
		Branches: map[git.BranchType]metadataBranch{
			git.Base: metadataForBranch(baseBranch, cfg), git.Target: metadataForBranch(targetBranch, cfg),
		},
		Applications: []metadataRecord{}, SkippedApplicationSets: []metadataRecord{},
	}
	for _, manifests := range [][]extract.ExtractedApp{baseManifests, targetManifests} {
		for _, app := range manifests {
			if app.Metadata == nil {
				return fmt.Errorf("missing original metadata for rendered Application %s", app.Name)
			}
			id, path := app.Id, app.SourcePath
			report.Applications = append(report.Applications, metadataRecord{
				Branch: app.Branch, Status: "rendered", DiffID: &id, DiffSourcePath: &path, ApplicationMetadata: app.Metadata,
			})
		}
	}
	for _, selection := range []*argoapplication.ArgoSelection{baseApps, targetApps} {
		for _, app := range selection.SkippedApps {
			if app.Metadata == nil {
				return fmt.Errorf("missing original metadata for skipped resource %s", app.Name)
			}
			record := metadataRecord{Branch: app.Branch, Status: "skipped", ApplicationMetadata: app.Metadata}
			if app.Kind == argoapplication.ApplicationSet {
				report.SkippedApplicationSets = append(report.SkippedApplicationSets, record)
			} else {
				report.Applications = append(report.Applications, record)
			}
		}
	}
	// Rendering completes in parallel. Sort the entire record, including labels,
	// so output does not depend on completion order, even for duplicate names.
	compare := func(a, b metadataRecord) int {
		left, _ := json.Marshal(a)
		right, _ := json.Marshal(b)
		return cmp.Compare(string(left), string(right))
	}
	slices.SortFunc(report.Applications, compare)
	slices.SortFunc(report.SkippedApplicationSets, compare)
	content, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	return utils.WriteFile(filepath.Join(cfg.OutputFolder, "applications.json"), string(content))
}

// Read only local Git metadata. A ref is not assumed to be a commit SHA, and
// prepared checkouts with .git removed have a null commitSha.
func metadataForBranch(branch *git.Branch, cfg *Config) metadataBranch {
	info := metadataBranch{Ref: branch.Name}
	if cfg.RepoSelector.Regex == nil {
		info.Repository = metadataRepository(cfg.RepoSelector.Repo)
	}
	repo, err := gogit.PlainOpen(branch.FolderName())
	if err != nil {
		return info
	}
	if head, err := repo.Head(); err == nil {
		sha := head.Hash().String()
		info.CommitSHA = &sha
	}
	if origin, err := repo.Remote("origin"); err == nil && len(origin.Config().URLs) > 0 {
		info.Repository = metadataRepository(origin.Config().URLs[0])
	}
	return info
}

// Do not export credentials or query/fragment payloads from repository URLs.
func metadataRepository(repository string) *string {
	if repository == "" {
		return nil
	}
	if strings.Contains(repository, "://") {
		u, err := url.Parse(repository)
		if err != nil {
			return nil
		}
		u.User, u.RawQuery, u.Fragment = nil, "", ""
		repository = u.String()
	} else {
		repository = strings.SplitN(strings.SplitN(repository, "?", 2)[0], "#", 2)[0]
		if _, remainder, found := strings.Cut(repository, "@"); found {
			repository = remainder
		}
	}
	return &repository
}
