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

package editormodel

import (
	"context"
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
	editorapi "kmodules.xyz/resource-metadata/apis/editor/v1alpha1"
	"kubepack.dev/lib-app/pkg/editor"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	driversapi "x-helm.dev/apimachinery/apis/drivers/v1alpha1"
	releasesapi "x-helm.dev/apimachinery/apis/releases/v1alpha1"
)

// fakeAuthorizer allows the "verb/resource" pairs in allow, and records every check.
type fakeAuthorizer struct {
	allow map[string]bool
	got   []authorizer.Attributes
}

func (f *fakeAuthorizer) Authorize(_ context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
	f.got = append(f.got, a)
	if f.allow[a.GetVerb()+"/"+a.GetResource()] {
		return authorizer.DecisionAllow, "", nil
	}
	return authorizer.DecisionNoOpinion, "because test", nil
}

var caller = &user.DefaultInfo{
	Name:   "tester",
	Groups: []string{"team-a", "system:authenticated"},
	Extra:  map[string][]string{"ace.appscode.com/org-id": {"1"}, "principalid": {"local://u-1"}},
}

func ctxWithUser() context.Context {
	return apirequest.WithUser(context.Background(), caller)
}

const (
	ns      = "demo"
	release = "demo"
)

// newClient sets up an AppRelease with a ConfigMap and a Secret component.
func newClient(t *testing.T) client.Client {
	t.Helper()

	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, driversapi.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{core.SchemeGroupVersion, driversapi.GroupVersion})
	mapper.Add(core.SchemeGroupVersion.WithKind("ConfigMap"), meta.RESTScopeNamespace)
	mapper.Add(core.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	mapper.Add(driversapi.GroupVersion.WithKind("AppRelease"), meta.RESTScopeNamespace)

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

func request() *editorapi.EditorModel {
	return &editorapi.EditorModel{Request: &editorapi.EditorModelRequest{
		ModelMetadata: releasesapi.ModelMetadata{Metadata: releasesapi.Metadata{
			Resource: kmapi.ResourceID{Version: "v1", Kind: "ConfigMap"},
			Release:  releasesapi.ObjectMeta{Name: release, Namespace: ns},
		}},
		Values: &runtime.RawExtension{Raw: []byte(`{"metadata":{"resource":{"version":"v1","kind":"ConfigMap"}}}`)},
	}}
}

func resourceKeys(out runtime.Object) []string {
	resources := out.(*editorapi.EditorModel).Response.Resources
	keys := make([]string, 0, len(resources))
	for _, res := range resources {
		keys = append(keys, res.Key)
	}
	sort.Strings(keys)
	return keys
}

func TestCreateAllowed(t *testing.T) {
	fa := &fakeAuthorizer{allow: map[string]bool{
		"get/appreleases": true, "list/configmaps": true, "get/configmaps": true, "list/secrets": true, "get/secrets": true,
	}}
	r := NewStorage(newClient(t), fa)

	out, err := r.Create(ctxWithUser(), request(), nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := resourceKeys(out); len(got) != 2 {
		t.Errorf("expected the ConfigMap and the Secret, got %v", got)
	}
	// The caller's identity, groups and extras are what is authorized; nothing is impersonated.
	for _, a := range fa.got {
		u := a.GetUser()
		if u.GetName() != "tester" || len(u.GetGroups()) != 2 || len(u.GetExtra()) != 2 {
			t.Fatalf("authorizer saw %+v, want the full caller", u)
		}
	}
}

func TestCreateAppReleaseDeniedIsForbidden(t *testing.T) {
	fa := &fakeAuthorizer{allow: map[string]bool{
		"list/configmaps": true, "get/configmaps": true, "list/secrets": true, "get/secrets": true,
	}}
	r := NewStorage(newClient(t), fa)

	out, err := r.Create(ctxWithUser(), request(), nil, nil)
	if !apierrors.IsForbidden(err) {
		t.Fatalf("expected Forbidden, got err=%v out=%v", err, out)
	}
}

// Without list on a component kind the request fails, as a list run as the caller would,
// instead of returning a model that silently misses that component.
func TestCreateComponentListDeniedIsForbidden(t *testing.T) {
	fa := &fakeAuthorizer{allow: map[string]bool{
		"get/appreleases": true, "list/configmaps": true, "get/configmaps": true,
	}}
	r := NewStorage(newClient(t), fa)

	out, err := r.Create(ctxWithUser(), request(), nil, nil)
	if !apierrors.IsForbidden(err) {
		t.Fatalf("expected Forbidden, got err=%v out=%v", err, out)
	}
}

func TestCreateMissingUserIsBadRequest(t *testing.T) {
	r := NewStorage(newClient(t), &fakeAuthorizer{})

	_, err := r.Create(context.Background(), request(), nil, nil)
	if !apierrors.IsBadRequest(err) {
		t.Fatalf("expected BadRequest for missing user, got %v", err)
	}
}

// With list but not get on Secrets, the authorized client drops the Secret from the model.
func TestCreateDropsComponentsCallerCannotGet(t *testing.T) {
	fa := &fakeAuthorizer{allow: map[string]bool{
		"get/appreleases": true, "list/configmaps": true, "get/configmaps": true, "list/secrets": true,
	}}
	r := NewStorage(newClient(t), fa)

	out, err := r.Create(ctxWithUser(), request(), nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cmKey, err := editor.ResourceKey("v1", "ConfigMap", release, "demo-config")
	if err != nil {
		t.Fatal(err)
	}
	if got := resourceKeys(out); len(got) != 1 || got[0] != cmKey {
		t.Errorf("expected only [%s], got %v", cmKey, got)
	}
}
