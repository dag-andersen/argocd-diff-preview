# Repo-server render testing

This is a coverage index, not an exhaustive input matrix. Add a case where it
can prove the behavior, rather than duplicating it at every layer.

| Behavior | Where to verify it |
| --- | --- |
| A local Helm input stays reachable outside the chart directory | `TestBuildManifestRequest_SingleSource_LocalChart_OutOfChartAbsoluteValueFile_StreamsBranchRoot` and `TestBuildManifestRequest_HelmFileParameterIsReachable`; real renders in `branch-18/target` and `helm-file-parameter/target` |
| A Helm `$ref` resolves from repository root, even if its source has a content path | `TestBuildManifestRequest_RefWithPathUsesRepositoryRoot` covers both value files and file parameters |
| A local Helm chart can combine `$ref` values with a repository-root-relative value file | `helm-mixed-value-files/target` requires a value from each file and changes only the repository-root file |
| A `.argocd-source.yaml` override can add a value file outside a local chart | `helm-source-override/target` changes only the sibling value file |
| Missing optional ref values do not force remote rendering | `TestLocalRefSourcesAvailableIgnoresOptionalMissingValueFile` and `TestLocalRefSourcesAvailableRejectsRequiredMissingValueFile` |
| A same-repo source or ref pinned to another revision is not read from the PR checkout | `TestBuildManifestRequest_SameRepoSource_NotRedirected_UsesRemoteRPC`, `TestBuildManifestRequest_SameRepoPrimaryWithNotRedirectedRef_UsesRemoteRPC`, and `TestRenderAppOfApps_PinnedChildUsesPinnedChart` |
| ApplicationSet `templatePatch` sources render with their redirected revisions | `branch-22/target` |
| Global Kustomize build options and kind-level API capabilities reach the renderer | `branch-19/target` and `branch-21/target` |

- Use `go test ./pkg/reposerverextract` for request and file reachability checks.
  Assert the requested revision and the reachable files, not the shape of the
  staging directory unless the layout itself is the behavior at risk.
- Use `make run-repo-server-fixture-tests` for real renders with checked-in
  inputs under `integration-test/fixture` and goldens under
  `integration-test/expected`. Use the wider integration suite for cases
  requiring remote inputs or other render methods. See the fixture guide in
  [AGENTS.md](../../AGENTS.md).

The audit in [#450](https://github.com/dag-andersen/argocd-diff-preview/pull/450)
is useful background. Environment placeholders and explicit source-type
overrides still need fixtures that demonstrate a rendering difference. Skipped
placeholders and stream selection alone do not verify those behaviors.
