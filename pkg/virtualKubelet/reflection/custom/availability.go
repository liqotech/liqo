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

	authorizationv1 "k8s.io/api/authorization/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
)

// ListAllowed reports whether this identity may list gvr on the cluster.
// A denied review returns false. When the review API itself cannot be called,
// it returns true: the per-namespace informer still skips a list that is
// forbidden or has no such resource, without blocking the rest of the namespace.
func ListAllowed(ctx context.Context, client kubernetes.Interface, gvr schema.GroupVersionResource) (bool, error) {
	review := &authorizationv1.SelfSubjectAccessReview{
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Verb:     "list",
				Group:    gvr.Group,
				Version:  gvr.Version,
				Resource: gvr.Resource,
			},
		},
	}
	response, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, review, metav1.CreateOptions{})
	if err != nil {
		if kerrors.IsForbidden(err) || kerrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	}
	return response.Status.Allowed, nil
}

// terminalReflectionError reports whether listing this resource can never succeed
// for the current identity. A missing namespace is not terminal: the namespace
// may be created after reflection starts.
func terminalReflectionError(err error) bool {
	if err == nil {
		return false
	}
	if kerrors.IsForbidden(err) || meta.IsNoMatchError(err) {
		return true
	}
	if !kerrors.IsNotFound(err) {
		return false
	}
	status, ok := err.(kerrors.APIStatus)
	if !ok {
		return true
	}
	details := status.Status().Details
	if details != nil && details.Kind == "namespaces" {
		return false
	}
	return true
}
