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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	ipamv1alpha1 "github.com/liqotech/liqo/apis/ipam/v1alpha1"
)

func newIPUnstructured(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "ipam.liqo.io/v1alpha1",
			"kind":       "IP",
			"metadata": map[string]interface{}{
				"name":      name,
				"namespace": "liqo",
			},
		},
	}
}

func newFakeIPDynamicClient(objects ...*unstructured.Unstructured) *dynamicfake.FakeDynamicClient {
	runtimeObjects := make([]runtime.Object, 0, len(objects))
	for _, obj := range objects {
		runtimeObjects = append(runtimeObjects, obj)
	}
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			ipamv1alpha1.IPGroupVersionResource: "IPList",
		}, runtimeObjects...)
}

func channelClosed(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestCheckDeletionCleanup(t *testing.T) {
	ctx := context.Background()

	testCases := []struct {
		name               string
		cleanup            func(context.Context, dynamic.Interface) error
		expectedSuccess    bool
		expectedQuitClosed bool
	}{
		{
			name: "cleanup removes leftover IP",
			cleanup: func(ctx context.Context, cl dynamic.Interface) error {
				return cl.Resource(ipamv1alpha1.IPGroupVersionResource).Namespace("liqo").
					Delete(ctx, "leftover-ip", metav1.DeleteOptions{})
			},
			expectedSuccess:    true,
			expectedQuitClosed: true,
		},
		{
			name: "cleanup returns error and IP remains",
			cleanup: func(context.Context, dynamic.Interface) error {
				return errors.New("cleanup failed")
			},
			expectedSuccess:    false,
			expectedQuitClosed: false,
		},
		{
			name: "cleanup leaves IP behind",
			cleanup: func(context.Context, dynamic.Interface) error {
				return nil
			},
			expectedSuccess:    false,
			expectedQuitClosed: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			dynClient := newFakeIPDynamicClient(newIPUnstructured("leftover-ip"))

			cleanupCalls := 0
			toCheck := &toCheckDeleted{
				gvr: ipamv1alpha1.IPGroupVersionResource,
				cleanup: func(ctx context.Context, cl dynamic.Interface) error {
					cleanupCalls++
					return tc.cleanup(ctx, cl)
				},
			}
			res := &resultType{Resource: *toCheck}
			quit := make(chan struct{})

			CheckDeletion(ctx, dynClient, res, quit, toCheck)

			g.Expect(cleanupCalls).To(Equal(1))
			g.Expect(res.Success).To(Equal(tc.expectedSuccess))
			g.Expect(channelClosed(quit)).To(Equal(tc.expectedQuitClosed))
		})
	}
}

func TestCheckDeletionClosesQuitOnlyOnce(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()

	dynClient := newFakeIPDynamicClient()
	toCheck := &toCheckDeleted{gvr: ipamv1alpha1.IPGroupVersionResource}
	res := &resultType{Resource: *toCheck}
	quit := make(chan struct{})

	g.Expect(func() {
		CheckDeletion(ctx, dynClient, res, quit, toCheck)
		CheckDeletion(ctx, dynClient, res, quit, toCheck)
	}).NotTo(Panic())
	g.Expect(res.Success).To(BeTrue())
	g.Expect(channelClosed(quit)).To(BeTrue())
}
