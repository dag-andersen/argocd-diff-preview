package fileparsing

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/dag-andersen/argocd-diff-preview/pkg/git"
	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

func TestParser(t *testing.T) {
	// Create a temporary directory for testing
	tempDir, err := os.MkdirTemp("", "test")
	assert.NoError(t, err)
	defer func() {
		if err := os.RemoveAll(tempDir); err != nil {
			t.Logf("Failed to remove temporary directory: %v", err)
		}
	}()

	// Create test YAML files
	testFiles := []struct {
		name    string
		content string
	}{
		{
			name: "test1.yaml",
			content: `apiVersion: v1
kind: Pod
metadata:
  name: test-pod`,
		},
		{
			name: "test2.yaml",
			content: `apiVersion: v1
kind: Service
metadata:
  name: test-service`,
		},
	}

	for _, file := range testFiles {
		err := os.WriteFile(filepath.Join(tempDir, file.name), []byte(file.content), 0644)
		assert.NoError(t, err)
	}

	t.Run("GetYamlFiles", func(t *testing.T) {
		files := GetYamlFiles(tempDir, nil)
		assert.Len(t, files, 2)
		assert.Contains(t, files, "test1.yaml")
		assert.Contains(t, files, "test2.yaml")
	})

	t.Run("ParseYaml", func(t *testing.T) {
		files := []string{"test1.yaml", "test2.yaml"}
		resources := ParseYaml(tempDir, files, git.BranchType(""))
		assert.Len(t, resources, 2)
	})

	t.Run("WithFileRegex", func(t *testing.T) {
		regex := regexp.MustCompile("test1.yaml")
		files := GetYamlFiles(tempDir, regex)
		assert.Len(t, files, 1)
		assert.Contains(t, files, "test1.yaml")
	})
}

func TestParseYamlDocumentSeparators(t *testing.T) {
	const first = "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: first\n"
	const second = "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: second\n"

	tests := []struct {
		name    string
		content string
	}{
		{name: "plain separator", content: first + "---\n" + second},
		{name: "trailing space", content: first + "--- \n" + second},
		{name: "trailing comment", content: first + "--- # second app\n" + second},
		{name: "indented document", content: first + "---\n  " + strings.ReplaceAll(second, "\n", "\n  ")},
		{name: "CRLF line endings", content: strings.ReplaceAll(first+"---\n"+second, "\n", "\r\n")},
		{name: "line longer than 64 KiB", content: first + "  annotations:\n    long: " + strings.Repeat("a", 70_000) + "\n---\n" + second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			assert.NoError(t, os.WriteFile(filepath.Join(dir, "apps.yaml"), []byte(tt.content), 0o600))

			var names []string
			for _, r := range ParseYaml(dir, []string{"apps.yaml"}, git.BranchType("")) {
				names = append(names, r.Yaml.GetName())
			}
			assert.Equal(t, []string{"first", "second"}, names)
		})
	}
}

// TestParseYamlSeparatorInsideStrings verifies that "---" appearing inside string
// values in valid YAML does not split a document, and that the value is preserved.
func TestParseYamlSeparatorInsideStrings(t *testing.T) {
	const header = "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: first\n  annotations:\n"
	const second = "---\napiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: second\n"

	tests := []struct {
		name     string
		note     string // YAML for the "note" annotation, indented under annotations
		expected string // expected parsed value of the "note" annotation
	}{
		{
			name:     "double quoted string",
			note:     `    note: "a --- b"` + "\n",
			expected: "a --- b",
		},
		{
			name:     "single quoted string",
			note:     `    note: '--- # not a comment'` + "\n",
			expected: "--- # not a comment",
		},
		{
			name:     "plain string ending with dashes",
			note:     "    note: ends with ---\n",
			expected: "ends with ---",
		},
		{
			name:     "plain string with dashes and no spaces",
			note:     "    note: a---b\n",
			expected: "a---b",
		},
		{
			name:     "literal block scalar",
			note:     "    note: |\n      line one\n      ---\n      line two\n",
			expected: "line one\n---\nline two\n",
		},
		{
			name:     "literal block scalar with separator lookalikes",
			note:     "    note: |\n      --- \n      --- # comment\n      ----\n",
			expected: "--- \n--- # comment\n----\n",
		},
		{
			name:     "literal block scalar starting with dashes",
			note:     "    note: |-\n      ---\n      rest\n",
			expected: "---\nrest",
		},
		{
			name:     "literal block scalar with keep chomping ending in dashes",
			note:     "    note: |+\n      text\n      ---\n\n",
			expected: "text\n---\n\n",
		},
		{
			name:     "folded block scalar",
			note:     "    note: >\n      folded\n      ---\n      text\n",
			expected: "folded --- text\n",
		},
		{
			name:     "embedded YAML manifest in block scalar",
			note:     "    note: |\n      ---\n      apiVersion: v1\n      kind: ConfigMap\n      ---\n      apiVersion: v1\n      kind: Secret\n",
			expected: "---\napiVersion: v1\nkind: ConfigMap\n---\napiVersion: v1\nkind: Secret\n",
		},
		{
			name:     "multi-line double quoted string",
			note:     "    note: \"first\n      --- second\"\n",
			expected: "first --- second",
		},
		{
			name:     "multi-line plain string",
			note:     "    note: first\n      ---\n      second\n",
			expected: "first --- second",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			content := header + tt.note + second
			assert.NoError(t, os.WriteFile(filepath.Join(dir, "apps.yaml"), []byte(content), 0o600))

			resources := ParseYaml(dir, []string{"apps.yaml"}, git.BranchType(""))

			var names []string
			for _, r := range resources {
				names = append(names, r.Yaml.GetName())
			}
			if !assert.Equal(t, []string{"first", "second"}, names) {
				return
			}
			assert.Equal(t, tt.expected, resources[0].Yaml.GetAnnotations()["note"])
		})
	}
}

// TestParseYamlTopLevelKeyStartingWithDashes verifies that a top-level key starting
// with "---" (valid YAML, since "---" must be followed by whitespace to be a marker)
// is not treated as a document separator.
func TestParseYamlTopLevelKeyStartingWithDashes(t *testing.T) {
	content := "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: first\n---extra: value\n" +
		"---\napiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: second\n"

	dir := t.TempDir()
	assert.NoError(t, os.WriteFile(filepath.Join(dir, "apps.yaml"), []byte(content), 0o600))

	resources := ParseYaml(dir, []string{"apps.yaml"}, git.BranchType(""))

	var names []string
	for _, r := range resources {
		names = append(names, r.Yaml.GetName())
	}
	if !assert.Equal(t, []string{"first", "second"}, names) {
		return
	}
	assert.Equal(t, "value", resources[0].Yaml.Object["---extra"])
}

func TestProcessYamlChunk(t *testing.T) {
	tests := []struct {
		name     string
		filename string
		chunk    string
		want     []Resource
		wantLog  string
	}{
		{
			name:     "valid application yaml",
			filename: "test.yaml",
			chunk: `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: test-app
spec:
  destination:
    namespace: default
    server: https://kubernetes.default.svc`,
			want: []Resource{
				{
					FileName: "test.yaml",
					Yaml: func() unstructured.Unstructured {
						var y unstructured.Unstructured
						err := yaml.Unmarshal([]byte(`apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: test-app
spec:
  destination:
    namespace: default
    server: https://kubernetes.default.svc`), &y)
						assert.NoError(t, err)
						return y
					}(),
				},
			},
		},
		{
			name:     "invalid yaml",
			filename: "invalid.yaml",
			chunk:    "invalid: :",
			want:     nil,
			wantLog:  "⚠️ Failed to parse YAML in file 'invalid.yaml'",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resource, ok := processYamlChunk(tt.filename, tt.chunk, git.BranchType(""))

			if tt.want == nil {
				assert.False(t, ok)
				assert.Nil(t, resource)
			} else {
				assert.True(t, ok)
				assert.NotNil(t, resource)
				assert.Equal(t, tt.want[0].FileName, resource.FileName)
				assert.Equal(t, tt.want[0].Yaml, resource.Yaml)
			}
		})
	}
}
