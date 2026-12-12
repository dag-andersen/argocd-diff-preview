# Output formats

## Markdown

The tool creates a Markdown file at `./output/diff.md`.

![](./assets/article-banner.png)


## HTML

The tool creates an HTML file at `./output/diff.html`.

![](./assets/html-example.png)

## Application metadata

Set `--output-app-metadata` (or `OUTPUT_APP_METADATA=true`) to write
`./output/applications.json`. The flag is independent of `--debug` and manifest
exports. It does not add rendering, ApplicationSet expansion, or cluster queries.

The version 1 format contains:

| Field | Meaning |
| --- | --- |
| `schemaVersion` | Format version, currently `1`. |
| `branches.base`, `branches.target` | Configured ref, local checkout `commitSha`, and definition `repository`. |
| `applications` | Successfully rendered Applications and skipped Applications discovered in the initial selection/expansion passes. |
| `skippedApplicationSets` | ApplicationSets skipped before expansion. Their children are not discovered. |
| `branch`, `status` | `base` or `target`; `rendered` or `skipped`. A rendered Application is not necessarily changed. |
| `diffId`, `diffSourcePath` | Existing rendered-manifest ID and source text used in the diff heading. Both are null for skipped resources. |
| `name`, `namespace`, `project`, `labels` | Original Application metadata captured before preview patching. |
| `sourcePath` | Repository-relative definition filename. Generated Applications use their parent's filename. |
| `applicationSet` | Original parent name and namespace; null for standalone Applications. |

For example, a generated Application can have this record:

```json
{
  "branch": "target",
  "status": "rendered",
  "diffId": "api-dev",
  "diffSourcePath": "apps/services.yaml",
  "name": "api-dev",
  "namespace": "team-argocd",
  "project": "platform",
  "labels": {"team": "platform"},
  "sourcePath": "apps/services.yaml",
  "applicationSet": {"name": "services", "namespace": "team-argocd"}
}
```

Missing namespaces and projects stay null. Generated Applications inherit their
parent's original namespace, as Argo CD assigns Applications to that namespace.
The preview namespace is never used as an original namespace.

Argo CD resolves the original generated project through a temporary template
annotation, `argocd-diff-preview/original-project`. The annotation is removed
before preview patching. Its key is reserved in ApplicationSet templates when
this flag is enabled. If a `templatePatch` removes the annotation, the project is
unknown and stays null.

The branch SHA comes from the local checkout, not the configured ref or an
Application's workload source revision. It is null if Git metadata was removed.
The repository comes from the checkout's `origin`, or the explicit `--repo` when
no origin is available. Credentials, URL queries, and fragments are removed.
With only a regex selector and no origin, the repository is null.

Each side retains its own metadata for additions, deletions, moves, and renames.
IDs use the existing per-run manifest IDs; they are not persistent resource IDs.
Use the original name and `diffSourcePath` to locate the corresponding heading.
For children found through `--traverse-app-of-apps`, `sourcePath` is null because
the tool knows only a rendered origin. `diffSourcePath` retains the existing
parent breadcrumb. Skipped traversal children are not included in this version.

Successful runs with no changes or no selected Applications still write valid
JSON, with empty arrays when applicable. `--dry-run` does not write this export
or expand ApplicationSets. Failed runs do not promise a complete export.
Annotations, Application specs, and workload manifests are excluded.

## Fully rendered manifests

The tool can optionally write the fully rendered manifests to disk via two flags:

### `--output-branch-manifests`

Writes all application manifests for each branch concatenated into a single file:

- `./output/base-branch.yaml`
- `./output/target-branch.yaml`

These files are always created when the flag is set - even if all applications rendered to empty output (the file will be empty in that case). You can pipe this output into any tool you like. For example, you could feed those files into [kube-score](https://github.com/zegl/kube-score) to check whether the score of your new branch goes up or down.

### `--output-app-manifests`

Writes each application's manifests to its own file, organised into branch-specific folders:

- `./output/base/<app-id>`
- `./output/target/<app-id>`

A file is written for every application, even if it rendered to empty output - so you can see at a glance which applications existed on each branch.

### `--include-helm-hooks`

Resources annotated with `helm.sh/hook` are removed from the diff and from both manifest outputs by default. Set `--include-helm-hooks` to keep them. Use it when a step needs to see everything a sync can create: for example, a check that scans manifests for container images, where an image used only by a hook Job would otherwise be missed.

Hooks are kept exactly as Argo CD rendered them, including types Argo CD never runs, such as Helm `test` hooks.
