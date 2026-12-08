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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
)

func TestOptionalInformerPreservesCacheOnForbiddenRelist(t *testing.T) {
	const ns, name = "tenant", "existing"
	gvr := schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "widgets"}
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvr.GroupVersion().WithKind("Widget"))
	obj.SetNamespace(ns)
	obj.SetName(name)
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "WidgetList"}, obj)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	stream := watch.NewRaceFreeFake()
	watching := make(chan struct{})
	started := sync.OnceFunc(func() { close(watching) })
	client.PrependWatchReactor(gvr.Resource, func(clienttesting.Action) (bool, watch.Interface, error) {
		started()
		return true, stream, nil
	})
	var denied atomic.Bool
	retried := make(chan struct{})
	var failures int
	client.PrependReactor("list", gvr.Resource, func(clienttesting.Action) (bool, runtime.Object, error) {
		if !denied.Load() {
			return false, nil, nil
		}
		failures++
		if failures == 2 {
			close(retried) // The first failed relist has already been processed.
		}
		return true, nil, kerrors.NewForbidden(gvr.GroupResource(), "", errors.New("list permission revoked"))
	})

	inf := startOptionalInformer(ctx, client, gvr, ns, "local", 0)
	select {
	case <-watching:
	case <-ctx.Done():
		t.Fatal("initial watch was not established")
	}
	denied.Store(true)
	stream.Error(&kerrors.NewResourceExpired("relist required").ErrStatus)
	select {
	case <-retried:
	case <-ctx.Done():
		t.Fatal("forbidden relist was not retried")
	}
	if _, err := inf.Lister().ByNamespace(ns).Get(name); err != nil {
		t.Fatalf("failed relist discarded the last known local object: %v", err)
	}
}
