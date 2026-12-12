/*
Copyright AppsCode Inc. and Contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package resourcemanifests

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"testing"

	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	apirequest "k8s.io/apiserver/pkg/endpoints/request"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	kmapi "kmodules.xyz/client-go/api/v1"
	rsapi "kmodules.xyz/resource-metadata/apis/meta/v1alpha1"
	uiapi "kmodules.xyz/resource-metadata/apis/ui/v1alpha1"
	"kubepack.dev/lib-app/pkg/editor"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	driversapi "x-helm.dev/apimachinery/apis/drivers/v1alpha1"
	releasesapi "x-helm.dev/apimachinery/apis/releases/v1alpha1"
)

// fakeAuthorizer allows the "verb/resource" pairs in allow and denies the rest.
type fakeAuthorizer struct {
	allow map[string]bool
}

func (f *fakeAuthorizer) Authorize(_ context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
	if f.allow[a.GetVerb()+"/"+a.GetResource()] {
		return authorizer.DecisionAllow, "", nil
	}
	return authorizer.DecisionNoOpinion, "because test", nil
}

func ctxWithUser() context.Context {
	return apirequest.WithUser(context.Background(), &user.DefaultInfo{Name: "tester"})
}

const (
	ns      = "demo"
	release = "demo"
)

// newClient sets up an AppRelease with a ConfigMap and a Secret component, and a
// ResourceEditor whose editor chart is a local directory, so no chart is downloaded.
func newClient(t *testing.T) client.Client {
	t.Helper()

	dir := t.TempDir()
	chartDir := filepath.Join(dir, "demo-editor")
	if err := os.MkdirAll(chartDir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"Chart.yaml":  "apiVersion: v2\nname: demo-editor\nversion: 0.1.0\n",
		"values.yaml": "metadata:\n  resource:\n    group: \"\"\n    version: v1\n    kind: ConfigMap\n",
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(chartDir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, driversapi.AddToScheme, uiapi.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{core.SchemeGroupVersion, driversapi.GroupVersion, uiapi.SchemeGroupVersion})
	mapper.Add(core.SchemeGroupVersion.WithKind("ConfigMap"), meta.RESTScopeNamespace)
	mapper.Add(core.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	mapper.Add(driversapi.GroupVersion.WithKind("AppRelease"), meta.RESTScopeNamespace)
	mapper.Add(uiapi.SchemeGroupVersion.WithKind(uiapi.ResourceKindResourceEditor), meta.RESTScopeRoot)

	labels := map[string]string{"app": release}
	cmKey, err := editor.ResourceKey("v1", "ConfigMap", release, "demo-config")
	if err != nil {
		t.Fatal(err)
	}
	secretKey, err := editor.ResourceKey("v1", "Secret", release, "demo-auth")
	if err != nil {
		t.Fatal(err)
	}

	objs := []client.Object{
		&uiapi.ResourceEditor{
			ObjectMeta: metav1.ObjectMeta{Name: "core-v1-configmaps"},
			Spec: uiapi.ResourceEditorSpec{
				Resource: kmapi.ResourceID{Version: "v1", Name: "configmaps", Kind: "ConfigMap", Scope: kmapi.NamespaceScoped},
				UI: &uiapi.UIParameters{
					Editor: &releasesapi.ChartSourceRef{
						Name:    "demo-editor",
						Version: "0.1.0",
						SourceRef: kmapi.TypedObjectReference{
							Kind: releasesapi.SourceKindLocal,
							Name: chartDir,
						},
					},
				},
			},
		},
		&driversapi.AppRelease{
			ObjectMeta: metav1.ObjectMeta{Name: release, Namespace: ns},
			Spec: driversapi.AppReleaseSpec{
				Components: []metav1.GroupVersionKind{
					{Version: "v1", Kind: "ConfigMap"},
					{Version: "v1", Kind: "Secret"},
				},
				Selector:     &metav1.LabelSelector{MatchLabels: labels},
				ResourceKeys: []string{cmKey, secretKey},
			},
		},
		&core.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "demo-config", Namespace: ns, Labels: labels}},
		&core.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "demo-auth", Namespace: ns, Labels: labels},
			Data:       map[string][]byte{"password": []byte("not-for-you")},
		},
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithObjects(objs...).Build()
}

func manifestsRequest() *rsapi.ResourceManifests {
	return &rsapi.ResourceManifests{Request: &rsapi.ResourceManifestsRequest{
		GroupVersionKind: metav1.GroupVersionKind{Version: "v1", Kind: "ConfigMap"},
		ObjectReference:  kmapi.ObjectReference{Namespace: ns, Name: release},
	}}
}

func objectNames(t *testing.T, out runtime.Object) []string {
	t.Helper()
	objects := out.(*rsapi.ResourceManifests).Response.Objects
	names := make([]string, 0, len(objects))
	for oid := range objects {
		id, err := kmapi.ParseObjectID(kmapi.OID(oid))
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, id.Kind+"/"+id.Name)
	}
	sort.Strings(names)
	return names
}

func TestCreateReturnsAllowedComponents(t *testing.T) {
	fa := &fakeAuthorizer{allow: map[string]bool{"get/appreleases": true, "get/configmaps": true, "get/secrets": true}}
	r := NewStorage(newClient(t), fa)

	out, err := r.Create(ctxWithUser(), manifestsRequest(), nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := objectNames(t, out); len(got) != 2 || got[0] != "ConfigMap/demo-config" || got[1] != "Secret/demo-auth" {
		t.Errorf("expected [ConfigMap/demo-config Secret/demo-auth], got %v", got)
	}
}

// A caller who cannot get Secrets must not receive the release's Secret.
func TestCreateDropsComponentsCallerCannotGet(t *testing.T) {
	fa := &fakeAuthorizer{allow: map[string]bool{"get/appreleases": true, "get/configmaps": true}}
	r := NewStorage(newClient(t), fa)

	out, err := r.Create(ctxWithUser(), manifestsRequest(), nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := objectNames(t, out); len(got) != 1 || got[0] != "ConfigMap/demo-config" {
		t.Errorf("expected only [ConfigMap/demo-config], got %v", got)
	}
}

// A caller who cannot get the AppRelease gets Forbidden, not its components.
func TestCreateAppReleaseDeniedIsForbidden(t *testing.T) {
	fa := &fakeAuthorizer{allow: map[string]bool{"get/configmaps": true, "get/secrets": true}}
	r := NewStorage(newClient(t), fa)

	out, err := r.Create(ctxWithUser(), manifestsRequest(), nil, nil)
	if !apierrors.IsForbidden(err) {
		t.Fatalf("expected Forbidden, got err=%v out=%v", err, out)
	}
}

func TestCreateMissingUserIsBadRequest(t *testing.T) {
	r := NewStorage(newClient(t), &fakeAuthorizer{})

	_, err := r.Create(context.Background(), manifestsRequest(), nil, nil)
	if !apierrors.IsBadRequest(err) {
		t.Fatalf("expected BadRequest for missing user, got %v", err)
	}
}
