package reposerverextract

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBuildManifestRequest_HelmFileParameterIsReachable(t *testing.T) {
	const repo = "https://github.com/org/repo.git"
	const payload = "message from the checkout\n"
	app := makeApp(t, `
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: chart}
spec:
  source:
    repoURL: https://github.com/org/repo.git
    targetRevision: preview
    path: apps/chart
    helm:
      fileParameters:
        - name: message
          path: placeholder
`)
	for _, tc := range []struct {
		name string
		path string
		file string
	}{
		{"in chart", "message.txt", "apps/chart/message.txt"},
		{"chart relative sibling", "../shared/message.txt", "apps/shared/message.txt"},
		{"repository root relative", "/shared/message.txt", "shared/message.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branchFolder := makeBranchFolder(t, "apps/chart")
			file := filepath.Join(branchFolder, tc.file)
			require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
			require.NoError(t, os.WriteFile(file, []byte(payload), 0o644))

			content, refs, multiple, err := splitSources(app)
			require.NoError(t, err)
			require.Len(t, content, 1)
			content[0].Helm.FileParameters[0].Path = tc.path
			req, streamDir, cleanup, err := buildManifestRequestForSource(app, content[0], refs, multiple, branchFolder, nil,
				manifestRequestRenderContext{repoSelector: testRepoSelector(t, repo), branch: "preview"})
			if cleanup != nil {
				t.Cleanup(cleanup)
			}
			require.NoError(t, err)
			require.NotEmpty(t, streamDir, "the file must come from the local checkout")
			require.Len(t, req.ApplicationSource.Helm.FileParameters, 1)
			path := req.ApplicationSource.Helm.FileParameters[0].Path
			root := filepath.Join(streamDir, req.ApplicationSource.Path)
			if filepath.IsAbs(path) {
				root = streamDir
			}
			rel, err := filepath.Rel(streamDir, filepath.Join(root, path))
			require.NoError(t, err)
			require.Contains(t, compressAndListEntries(t, streamDir), rel, "file parameter must be in the tarball")
			got, err := os.ReadFile(filepath.Join(streamDir, rel))
			require.NoError(t, err)
			require.Equal(t, payload, string(got))
		})
	}
}
