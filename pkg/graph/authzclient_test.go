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

package graph

import (
	"context"
	"testing"

	core "k8s.io/api/core/v1"
	rbac "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	rbaclisters "k8s.io/client-go/listers/rbac/v1"
	"k8s.io/client-go/tools/cache"
	rbacauthz "kmodules.xyz/authorizer/rbac"
)

// rbacAuthorizerWith returns the kmodules RBAC authorizer (what the server uses) over the given objects.
func rbacAuthorizerWith(t *testing.T, objs ...any) *rbacauthz.RBACAuthorizer {
	t.Helper()
	idx := func() cache.Indexer {
		return cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	}
	roles, rbs, crs, crbs := idx(), idx(), idx(), idx()
	for _, o := range objs {
		var err error
		switch o.(type) {
		case *rbac.Role:
			err = roles.Add(o)
		case *rbac.RoleBinding:
			err = rbs.Add(o)
		case *rbac.ClusterRole:
			err = crs.Add(o)
		case *rbac.ClusterRoleBinding:
			err = crbs.Add(o)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return rbacauthz.New(
		&rbacauthz.RoleGetter{Lister: rbaclisters.NewRoleLister(roles)},
		&rbacauthz.RoleBindingLister{Lister: rbaclisters.NewRoleBindingLister(rbs)},
		&rbacauthz.ClusterRoleGetter{Lister: rbaclisters.NewClusterRoleLister(crs)},
		&rbacauthz.ClusterRoleBindingLister{Lister: rbaclisters.NewClusterRoleBindingLister(crbs)},
	)
}

// A namespaced Role, even one on */*, must not authorize a cluster-scoped object just
// because the caller names its own namespace in the request.
func TestCanAccessIgnoresNamespaceForClusterScopedKinds(t *testing.T) {
	authz := rbacAuthorizerWith(t,
		&rbac.Role{
			ObjectMeta: metav1.ObjectMeta{Name: "all", Namespace: "team"},
			Rules:      []rbac.PolicyRule{{APIGroups: []string{"*"}, Resources: []string{"*"}, Verbs: []string{"*"}}},
		},
		&rbac.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: "all", Namespace: "team"},
			RoleRef:    rbac.RoleRef{APIGroup: rbac.GroupName, Kind: "Role", Name: "all"},
			Subjects:   []rbac.Subject{{Kind: rbac.UserKind, APIGroup: rbac.GroupName, Name: "tester"}},
		},
	)
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{core.SchemeGroupVersion})
	mapper.Add(core.SchemeGroupVersion.WithKind("Node"), meta.RESTScopeRoot)
	mapper.Add(core.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	u := &user.DefaultInfo{Name: "tester"}

	ok, _, err := CanAccess(context.Background(), authz, u, mapper, "get", schema.GroupKind{Kind: "Node"}, "team", "node-1")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Error("a namespaced Role authorized get on a cluster-scoped Node")
	}

	ok, _, err = CanAccess(context.Background(), authz, u, mapper, "get", schema.GroupKind{Kind: "Secret"}, "team", "s")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Error("the Role should still authorize namespaced objects in its namespace")
	}
}
