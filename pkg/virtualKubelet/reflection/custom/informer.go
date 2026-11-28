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
	"sync"
	"sync/atomic"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"
)

// namespaceGVRInformer lists one custom resource in one namespace.
// A list the API will never serve (missing resource, or forbidden) syncs as
// an empty skipped cache. The shared dynamic factory is not used, so that
// failure cannot keep every other reflector in the namespace from starting.
type namespaceGVRInformer struct {
	client    dynamic.Interface
	gvr       schema.GroupVersionResource
	namespace string

	informer cache.SharedIndexInformer
	skipped  atomic.Bool
	logSkip  sync.Once
}

func newNamespaceGVRInformer(client dynamic.Interface, gvr schema.GroupVersionResource, namespace string, resync time.Duration) *namespaceGVRInformer {
	inf := &namespaceGVRInformer{
		client:    client,
		gvr:       gvr,
		namespace: namespace,
	}
	lw := &cache.ListWatch{
		ListFunc: func(options metav1.ListOptions) (runtime.Object, error) {
			return inf.list(context.Background(), options)
		},
		WatchFunc: func(options metav1.ListOptions) (watch.Interface, error) {
			return inf.watch(context.Background(), options)
		},
		ListWithContextFunc: inf.list,
		WatchFuncWithContext: func(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
			return inf.watch(ctx, options)
		},
	}
	inf.informer = cache.NewSharedIndexInformerWithOptions(
		cache.ToListWatcherWithWatchListSemantics(lw, client),
		&unstructured.Unstructured{},
		cache.SharedIndexInformerOptions{
			ResyncPeriod:      resync,
			Indexers:          cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc},
			ObjectDescription: gvr.String(),
		},
	)
	return inf
}

func (i *namespaceGVRInformer) start(stopCh <-chan struct{}) {
	go i.informer.Run(stopCh)
}

func (i *namespaceGVRInformer) HasSynced() bool {
	return i.informer.HasSynced()
}

func (i *namespaceGVRInformer) Skipped() bool {
	return i.skipped.Load()
}

func (i *namespaceGVRInformer) lister() cache.GenericNamespaceLister {
	return cache.NewGenericLister(i.informer.GetIndexer(), i.gvr.GroupResource()).ByNamespace(i.namespace)
}

func (i *namespaceGVRInformer) list(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
	list, err := i.client.Resource(i.gvr).Namespace(i.namespace).List(ctx, options)
	if err == nil || !terminalReflectionError(err) {
		return list, err
	}
	i.markSkipped(err)
	return &unstructured.UnstructuredList{}, nil
}

func (i *namespaceGVRInformer) watch(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
	if i.skipped.Load() {
		return newIdleWatch(), nil
	}
	watcher, err := i.client.Resource(i.gvr).Namespace(i.namespace).Watch(ctx, options)
	if err == nil || !terminalReflectionError(err) {
		return watcher, err
	}
	// Return the error so a watch-list attempt falls back to list. The list
	// then syncs an empty cache and later watches stay open without retrying.
	i.markSkipped(err)
	return nil, err
}

func (i *namespaceGVRInformer) markSkipped(err error) {
	i.skipped.Store(true)
	i.logSkip.Do(func() {
		klog.Warningf("Skipping reflection of %s in namespace %q: %v", i.gvr, i.namespace, err)
	})
}

// idleWatch stays open until Stop. The informer has already synced an empty
// list, and a retrying watch would log the same terminal error forever.
type idleWatch struct {
	ch   chan watch.Event
	once sync.Once
}

func newIdleWatch() watch.Interface {
	return &idleWatch{ch: make(chan watch.Event)}
}

func (w *idleWatch) Stop() {
	w.once.Do(func() { close(w.ch) })
}

func (w *idleWatch) ResultChan() <-chan watch.Event {
	return w.ch
}
