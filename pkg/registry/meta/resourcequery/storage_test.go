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

package resourcequery

import (
	"context"
	"encoding/json"
	"testing"

	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	apirequest "k8s.io/apiserver/pkg/endpoints/request"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	kmapi "kmodules.xyz/client-go/api/v1"
	rsapi "kmodules.xyz/resource-metadata/apis/meta/v1alpha1"
	sharedapi "kmodules.xyz/resource-metadata/apis/shared"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// fakeAuthorizer allows only the Secrets named in allow, and records every check.
type fakeAuthorizer struct {
	allow map[string]bool
	got   []authorizer.Attributes
}

func (f *fakeAuthorizer) Authorize(_ context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
	f.got = append(f.got, a)
	if a.GetVerb() == "get" && a.GetResource() == "secrets" && f.allow[a.GetName()] {
		return authorizer.DecisionAllow, "", nil
	}
	return authorizer.DecisionNoOpinion, "because test", nil
}

func ctxWithUser() context.Context {
	return apirequest.WithUser(context.Background(), &user.DefaultInfo{Name: "tester"})
}

func newClient(objs ...client.Object) client.Client {
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{core.SchemeGroupVersion})
	mapper.Add(core.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	return fake.NewClientBuilder().
		WithScheme(clientgoscheme.Scheme).
		WithRESTMapper(mapper).
		WithObjects(objs...).
		Build()
}

func secret(name string) *core.Secret {
	return &core.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "demo", Labels: map[string]string{"app": "demo"}},
		Data:       map[string][]byte{"password": []byte("not-for-you")},
	}
}

var secretID = kmapi.ResourceID{Version: "v1", Kind: "Secret"}

func query(src rsapi.SourceInfo) *rsapi.ResourceQuery {
	return &rsapi.ResourceQuery{Request: &rsapi.ResourceQueryRequest{Source: src, OutputFormat: rsapi.OutputFormatObject}}
}

// A caller who cannot get a Secret must not receive it through a ResourceQuery that is
// served with the server's own permissions.
func TestCreateGetDeniedIsForbidden(t *testing.T) {
	fa := &fakeAuthorizer{}
	r := NewStorage(newClient(secret("db-auth")), fa)

	out, err := r.Create(ctxWithUser(), query(rsapi.SourceInfo{Resource: secretID, Namespace: "demo", Name: "db-auth"}), nil, nil)
	if !apierrors.IsForbidden(err) {
		t.Fatalf("expected Forbidden, got err=%v out=%v", err, out)
	}
	if len(fa.got) == 0 {
		t.Fatal("authorizer was not consulted")
	}
	a := fa.got[0]
	if a.GetUser().GetName() != "tester" || a.GetVerb() != "get" || a.GetResource() != "secrets" ||
		a.GetNamespace() != "demo" || a.GetName() != "db-auth" {
		t.Errorf("unexpected check: user=%q verb=%q resource=%q ns=%q name=%q",
			a.GetUser().GetName(), a.GetVerb(), a.GetResource(), a.GetNamespace(), a.GetName())
	}
}

func TestCreateGetAllowed(t *testing.T) {
	fa := &fakeAuthorizer{allow: map[string]bool{"db-auth": true}}
	r := NewStorage(newClient(secret("db-auth")), fa)

	out, err := r.Create(ctxWithUser(), query(rsapi.SourceInfo{Resource: secretID, Namespace: "demo", Name: "db-auth"}), nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	obj := out.(*rsapi.ResourceQuery).Response.Object.(*unstructured.Unstructured)
	if obj.GetName() != "db-auth" {
		t.Errorf("expected db-auth, got %q", obj.GetName())
	}
}

// A selector query returns only the objects the caller may get.
func TestCreateListKeepsOnlyAllowed(t *testing.T) {
	fa := &fakeAuthorizer{allow: map[string]bool{"visible": true}}
	r := NewStorage(newClient(secret("visible"), secret("hidden")), fa)

	src := rsapi.SourceInfo{
		Resource:  secretID,
		Namespace: "demo",
		Selector:  &metav1.LabelSelector{MatchLabels: map[string]string{"app": "demo"}},
	}
	out, err := r.Create(ctxWithUser(), query(src), nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	list := out.(*rsapi.ResourceQuery).Response.Object.(*unstructured.UnstructuredList)
	if len(list.Items) != 1 || list.Items[0].GetName() != "visible" {
		names := make([]string, 0, len(list.Items))
		for _, item := range list.Items {
			names = append(names, item.GetName())
		}
		t.Errorf("expected only [visible], got %v", names)
	}
}

func TestCreateMissingUserIsBadRequest(t *testing.T) {
	r := NewStorage(newClient(secret("db-auth")), &fakeAuthorizer{allow: map[string]bool{"db-auth": true}})

	_, err := r.Create(context.Background(), query(rsapi.SourceInfo{Resource: secretID, Namespace: "demo", Name: "db-auth"}), nil, nil)
	if !apierrors.IsBadRequest(err) {
		t.Fatalf("expected BadRequest for missing user, got %v", err)
	}
}

// Graph refs are not read through the authorized client, so they are filtered on their own.
func TestFilterRefsKeepsOnlyAllowed(t *testing.T) {
	fa := &fakeAuthorizer{allow: map[string]bool{"visible": true}}
	r := NewStorage(newClient(), fa)

	refs := []kmapi.ObjectReference{{Namespace: "demo", Name: "hidden"}, {Namespace: "demo", Name: "visible"}}
	rid := &kmapi.ResourceID{Version: "v1", Kind: "Secret"}
	kept, err := r.filterRefs(ctxWithUser(), &user.DefaultInfo{Name: "tester"}, rid, refs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(kept) != 1 || kept[0].Name != "visible" {
		t.Errorf("expected only [visible], got %v", kept)
	}
}

// Create must filter the refs a GraphQL target query returns, since they are not read
// through the authorized client.
func TestCreateGraphQLRefsKeepsOnlyAllowed(t *testing.T) {
	orig := execRawQuery
	defer func() { execRawQuery = orig }()
	execRawQuery = func(_ context.Context, _ client.Client, _ kmapi.OID, _ sharedapi.ResourceLocator) (*kmapi.ResourceID, []kmapi.ObjectReference, error) {
		return &kmapi.ResourceID{Version: "v1", Kind: "Secret"},
			[]kmapi.ObjectReference{{Namespace: "demo", Name: "hidden"}, {Namespace: "demo", Name: "visible"}}, nil
	}

	fa := &fakeAuthorizer{allow: map[string]bool{"db-auth": true, "visible": true}}
	r := NewStorage(newClient(secret("db-auth")), fa)

	in := query(rsapi.SourceInfo{Resource: secretID, Namespace: "demo", Name: "db-auth"})
	in.Request.OutputFormat = rsapi.OutputFormatRef
	in.Request.Target = &sharedapi.ResourceLocator{
		Ref:   metav1.GroupKind{Kind: "Secret"},
		Query: sharedapi.ResourceQuery{Type: sharedapi.GraphQLQuery, ByLabel: kmapi.EdgeLabelOffshoot},
	}
	out, err := r.Create(ctxWithUser(), in, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var refs []kmapi.ObjectReference
	if err := json.Unmarshal(out.(*rsapi.ResourceQuery).Response.Raw, &refs); err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].Name != "visible" {
		t.Errorf("expected only [visible], got %v", refs)
	}
}
