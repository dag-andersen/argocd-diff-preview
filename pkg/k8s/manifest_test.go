package k8s

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery/cached/memory"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	clienttesting "k8s.io/client-go/testing"
)

func TestApplyManifestConflicts(t *testing.T) {
	t.Parallel()

	quotaConflict := apierrors.NewConflict(schema.GroupResource{Resource: "resourcequotas"}, "default-quota", fmt.Errorf("the object has been modified"))
	fieldConflict := apierrors.NewConflict(schema.GroupResource{Group: "argoproj.io", Resource: "applications"}, "preview-app", fmt.Errorf("field is owned by another manager"))
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "resourcequotas"}, "default-quota", fmt.Errorf("exceeded quota"))
	invalid := apierrors.NewBadRequest("invalid manifest")

	tests := []struct {
		name         string
		responses    []*apierrors.StatusError
		wantAttempts int32
		wantError    *apierrors.StatusError
	}{
		{name: "success", wantAttempts: 1},
		{name: "transient quota conflicts", responses: []*apierrors.StatusError{quotaConflict, quotaConflict, nil}, wantAttempts: 3},
		{name: "persistent quota conflict", responses: []*apierrors.StatusError{quotaConflict}, wantAttempts: 4, wantError: quotaConflict},
		{name: "persistent field ownership conflict", responses: []*apierrors.StatusError{fieldConflict}, wantAttempts: 4, wantError: fieldConflict},
		{name: "quota exhausted", responses: []*apierrors.StatusError{forbidden}, wantAttempts: 1, wantError: forbidden},
		{name: "invalid request", responses: []*apierrors.StatusError{invalid}, wantAttempts: 1, wantError: invalid},
		{name: "conflict followed by non-conflict error", responses: []*apierrors.StatusError{quotaConflict, forbidden}, wantAttempts: 2, wantError: forbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			app := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"name": "preview-app"},
				"spec":       map[string]any{"project": "default"},
			}}
			manifest, err := json.Marshal(app)
			require.NoError(t, err)

			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := int(attempts.Add(1)) - 1
				assert.Equal(t, http.MethodPatch, r.Method)
				assert.Equal(t, "/apis/argoproj.io/v1alpha1/namespaces/preview/applications/preview-app", r.URL.Path)
				assert.Equal(t, "application/apply-patch+yaml", r.Header.Get("Content-Type"))
				assert.Equal(t, "argocd-diff-preview", r.URL.Query().Get("fieldManager"))
				assert.NotEqual(t, "true", r.URL.Query().Get("force"))
				body, readErr := io.ReadAll(r.Body)
				assert.NoError(t, readErr)
				assert.JSONEq(t, string(manifest), string(body))

				w.Header().Set("Content-Type", "application/json")
				if len(tt.responses) > 0 {
					response := tt.responses[min(attempt, len(tt.responses)-1)]
					if response != nil {
						status := response.ErrStatus.DeepCopy()
						status.APIVersion = "v1"
						status.Kind = "Status"
						w.WriteHeader(int(status.Code))
						assert.NoError(t, json.NewEncoder(w).Encode(status))
						return
					}
				}
				assert.NoError(t, json.NewEncoder(w).Encode(app))
			}))
			t.Cleanup(server.Close)

			clientSet, err := dynamic.NewForConfig(&rest.Config{Host: server.URL})
			require.NoError(t, err)
			discovery := &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{Resources: []*metav1.APIResourceList{
				{
					GroupVersion: "argoproj.io/v1alpha1",
					APIResources: []metav1.APIResource{{Name: "applications", Kind: "Application", Namespaced: true}},
				},
			}}}
			client := &Client{
				clientSet: clientSet,
				mapper:    restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(discovery)),
			}

			err = client.ApplyManifest(app, "test", "preview")
			assert.Equal(t, tt.wantAttempts, attempts.Load())
			if tt.wantError == nil {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), "failed to apply Application/preview-app")
			assert.Contains(t, err.Error(), tt.wantError.Error())
			assert.Equal(t, apierrors.ReasonForError(tt.wantError), apierrors.ReasonForError(err))
		})
	}
}
