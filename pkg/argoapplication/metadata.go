package argoapplication

import (
	"fmt"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const originalProjectAnnotation = "argocd-diff-preview/original-project"

// ResourceIdentity is the identity before preview patching. A missing namespace
// stays null; it is never replaced with the preview namespace.
type ResourceIdentity struct {
	Name      string  `json:"name"`
	Namespace *string `json:"namespace"`
}

// ApplicationMetadata contains only navigation and ownership metadata. It does
// not contain annotations, Application specs, or rendered workloads.
type ApplicationMetadata struct {
	ResourceIdentity
	Project        *string           `json:"project"`
	Labels         map[string]string `json:"labels"`
	SourcePath     *string           `json:"sourcePath"`
	ApplicationSet *ResourceIdentity `json:"applicationSet"`
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// CaptureMetadata must run before the first patch. Repeated calls deliberately
// keep the original snapshot, including across repeated patching passes.
func (a *ArgoResource) CaptureMetadata(sourcePath *string, applicationSet *ResourceIdentity) {
	if a.Metadata != nil || a.Yaml == nil {
		return
	}
	project, _, _ := unstructured.NestedString(a.Yaml.Object, "spec", "project")
	labels := a.Yaml.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	a.Metadata = &ApplicationMetadata{
		ResourceIdentity: ResourceIdentity{Name: a.Yaml.GetName(), Namespace: optionalString(a.Yaml.GetNamespace())},
		Project:          optionalString(project), Labels: labels, SourcePath: sourcePath, ApplicationSet: applicationSet,
	}
	if a.Kind == ApplicationSet {
		a.generationProject, _, _ = unstructured.NestedString(a.Yaml.Object, "spec", "template", "spec", "project")
	}
}

// GenerationManifest carries the original project as a temporary template
// annotation. Argo CD resolves it in the same expansion pass as the Application.
// The actual project must remain default: the generation API rejects templated
// projects and checks that the AppProject exists in the preview instance.
// The annotation is removed from each generated Application before patching.
func (a *ArgoResource) GenerationManifest() (*unstructured.Unstructured, error) {
	if a.Metadata == nil {
		return a.Yaml, nil
	}
	yaml := a.Yaml.DeepCopy()
	template, _, err := unstructured.NestedMap(yaml.Object, "spec", "template")
	if err != nil {
		return nil, err
	}
	if err := annotateOriginalProject(template, a.generationProject); err != nil {
		return nil, err
	}
	if err := unstructured.SetNestedMap(yaml.Object, template, "spec", "template"); err != nil {
		return nil, err
	}
	// Generator-specific templates override the base template. Copy their
	// project into the same annotation when they explicitly override it.
	generators, _, err := unstructured.NestedSlice(yaml.Object, "spec", "generators")
	if err != nil {
		return nil, err
	}
	if err := annotateGeneratorProjects(generators); err != nil {
		return nil, err
	}
	if generators != nil {
		if err := unstructured.SetNestedSlice(yaml.Object, generators, "spec", "generators"); err != nil {
			return nil, err
		}
	}
	return yaml, nil
}

func annotateOriginalProject(template map[string]any, project string) error {
	annotations, _, err := unstructured.NestedStringMap(template, "metadata", "annotations")
	if err != nil {
		return err
	}
	if annotations == nil {
		annotations = map[string]string{}
	}
	if _, exists := annotations[originalProjectAnnotation]; exists {
		return fmt.Errorf("annotation %s is reserved for --output-app-metadata", originalProjectAnnotation)
	}
	annotations[originalProjectAnnotation] = project
	return unstructured.SetNestedStringMap(template, annotations, "metadata", "annotations")
}

func annotateGeneratorProjects(generators []any) error {
	for _, value := range generators {
		generator, ok := value.(map[string]any)
		if !ok {
			continue
		}
		if template, ok := generator["template"].(map[string]any); ok {
			annotations, _, _ := unstructured.NestedStringMap(template, "metadata", "annotations")
			if _, exists := annotations[originalProjectAnnotation]; exists {
				return fmt.Errorf("annotation %s is reserved for --output-app-metadata", originalProjectAnnotation)
			}
			if project, found, _ := unstructured.NestedString(template, "spec", "project"); found {
				if err := annotateOriginalProject(template, project); err != nil {
					return err
				}
			}
		}
		// Only walk nested generator definitions, never arbitrary generator data.
		for _, kind := range []string{"matrix", "merge"} {
			nested, _, err := unstructured.NestedSlice(generator, kind, "generators")
			if err != nil {
				return err
			}
			if err := annotateGeneratorProjects(nested); err != nil {
				return err
			}
			if nested != nil {
				if err := unstructured.SetNestedSlice(generator, nested, kind, "generators"); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// CaptureGeneratedMetadata records the actual parent used for expansion. No
// labels, filename conventions, or controller ownerReferences are needed.
func (a *ArgoResource) CaptureGeneratedMetadata(parent *ArgoResource) {
	if parent.Metadata != nil {
		a.CaptureMetadata(parent.Metadata.SourcePath, &parent.Metadata.ResourceIdentity)
		// Argo CD assigns the parent's namespace to generated Applications.
		// Use its original namespace, including null when it was absent.
		a.Metadata.Namespace = parent.Metadata.Namespace
		annotations := a.Yaml.GetAnnotations()
		a.Metadata.Project = optionalString(annotations[originalProjectAnnotation])
		delete(annotations, originalProjectAnnotation)
		if len(annotations) == 0 {
			unstructured.RemoveNestedField(a.Yaml.Object, "metadata", "annotations")
		} else {
			a.Yaml.SetAnnotations(annotations)
		}
	}
}
