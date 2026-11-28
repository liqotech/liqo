// Copyright 2019-2026 The Liqo Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package custom

import (
	"context"
	"errors"
	"testing"

	authorizationv1 "k8s.io/api/authorization/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

func TestTerminalReflectionError(t *testing.T) {
	t.Parallel()

	forbidden := kerrors.NewForbidden(schema.GroupResource{Group: "vm.virtfusion.com", Resource: "virtfusionvms"}, "", errors.New("not allowed"))
	if !terminalReflectionError(forbidden) {
		t.Fatal("forbidden list must skip the resource")
	}

	missing := &kerrors.StatusError{ErrStatus: metav1.Status{
		Reason:  metav1.StatusReasonNotFound,
		Code:    404,
		Message: "the server could not find the requested resource",
	}}
	if !terminalReflectionError(missing) {
		t.Fatal("missing resource must skip the resource")
	}
	if !terminalReflectionError(&meta.NoResourceMatchError{PartialResource: schema.GroupVersionResource{Group: "example.io", Resource: "widgets"}}) {
		t.Fatal("no match must skip the resource")
	}

	namespaceMissing := kerrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "tenant")
	if terminalReflectionError(namespaceMissing) {
		t.Fatal("a missing namespace is created later and must be retried")
	}
	if terminalReflectionError(kerrors.NewServiceUnavailable("apiserver shutting down")) {
		t.Fatal("an unavailable apiserver must be retried")
	}
	if terminalReflectionError(nil) {
		t.Fatal("nil error is not terminal")
	}
}

func TestListAllowed(t *testing.T) {
	t.Parallel()

	gvr := schema.GroupVersionResource{Group: "vm.proxmox.com", Version: "v1alpha1", Resource: "proxmoxvms"}
	ctx := context.Background()

	denied := fake.NewSimpleClientset()
	allowed, err := ListAllowed(ctx, denied, gvr)
	if err != nil {
		t.Fatal(err)
	}
	if allowed {
		t.Fatal("an empty access review denies the list")
	}

	granted := fake.NewSimpleClientset()
	granted.PrependReactor("create", "selfsubjectaccessreviews", func(action clienttesting.Action) (bool, runtime.Object, error) {
		review := action.(clienttesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview)
		review.Status.Allowed = true
		return true, review, nil
	})
	allowed, err = ListAllowed(ctx, granted, gvr)
	if err != nil {
		t.Fatal(err)
	}
	if !allowed {
		t.Fatal("an allowed review must keep the resource")
	}

	unavailable := fake.NewSimpleClientset()
	unavailable.PrependReactor("create", "selfsubjectaccessreviews", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, kerrors.NewForbidden(
			schema.GroupResource{Group: "authorization.k8s.io", Resource: "selfsubjectaccessreviews"}, "", errors.New("not allowed"))
	})
	allowed, err = ListAllowed(ctx, unavailable, gvr)
	if err != nil {
		t.Fatal(err)
	}
	if !allowed {
		t.Fatal("a forbidden review API must leave the decision to the informer")
	}
}
