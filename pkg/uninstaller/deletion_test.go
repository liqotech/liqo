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

package uninstaller

import (
	"context"
	"errors"
	"testing"

	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	ipamv1alpha1 "github.com/liqotech/liqo/apis/ipam/v1alpha1"
)

func TestDeleteIPs(t *testing.T) {
	ctx := context.Background()

	t.Run("ignores NotFound and deletes remaining IPs", func(t *testing.T) {
		g := NewWithT(t)
		dynClient := newFakeIPDynamicClient(
			newIPUnstructured("ip-1"),
			newIPUnstructured("ip-2"),
		)

		deleteCalls := 0
		dynClient.PrependReactor("delete", "ips", func(k8stesting.Action) (bool, runtime.Object, error) {
			deleteCalls++
			if deleteCalls == 1 {
				return true, nil, apierrors.NewNotFound(ipamv1alpha1.IPGroupVersionResource.GroupResource(), "ip-1")
			}
			return false, nil, nil
		})

		g.Expect(DeleteIPs(ctx, dynClient)).To(Succeed())
		g.Expect(deleteCalls).To(Equal(2))
	})

	t.Run("returns non-NotFound errors", func(t *testing.T) {
		g := NewWithT(t)
		dynClient := newFakeIPDynamicClient(newIPUnstructured("ip-1"))

		dynClient.PrependReactor("delete", "ips", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewInternalError(errors.New("boom"))
		})

		g.Expect(DeleteIPs(ctx, dynClient)).To(HaveOccurred())
	})
}
