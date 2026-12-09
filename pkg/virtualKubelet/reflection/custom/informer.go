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
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"

	"github.com/liqotech/liqo/pkg/virtualKubelet/reflection/options"
)

func requiredInformers(opts *options.NamespacedOpts, gvr schema.GroupVersionResource,
	handler cache.ResourceEventHandler) (local, remote informers.GenericInformer) {
	local, remote = opts.LocalDynamicFactory.ForResource(gvr), opts.RemoteDynamicFactory.ForResource(gvr)
	for _, inf := range []informers.GenericInformer{local, remote} {
		_, err := inf.Informer().AddEventHandler(handler)
		utilruntime.Must(err)
	}
	return local, remote
}

func optionalInformers(opts *options.NamespacedOpts, gvr schema.GroupVersionResource,
	handler cache.ResourceEventHandler) (local, remote informers.GenericInformer) {
	ctx := opts.InformerContext
	local = startOptionalInformer(ctx, opts.LocalDynamicClient, gvr, opts.LocalNamespace, "local", opts.InformerResyncPeriod)
	remote = startOptionalInformer(ctx, opts.RemoteDynamicClient, gvr, opts.RemoteNamespace, "remote", opts.InformerResyncPeriod)

	// A denied list may never succeed. Don't queue every key from the readable side
	// while waiting. A handler added after sync receives the existing objects as adds,
	// including objects that appeared before permissions were granted.
	go func() {
		if !cache.WaitForCacheSync(ctx.Done(), local.Informer().HasSynced, remote.Informer().HasSynced) {
			return
		}
		for _, inf := range []informers.GenericInformer{local, remote} {
			if _, err := inf.Informer().AddEventHandler(handler); err != nil {
				if ctx.Err() == nil {
					klog.ErrorS(err, "Registering optional resource handler", "resource", gvr, "namespace", opts.LocalNamespace)
				}
				return
			}
		}
	}()
	return local, remote
}

// Keep optional informers out of the shared factories' WaitForCacheSync, but use the
// same client-go list/watch implementation: API errors back off and never replace the cache.
func startOptionalInformer(ctx context.Context, client dynamic.Interface, gvr schema.GroupVersionResource,
	namespace, cluster string, resync time.Duration) informers.GenericInformer {
	inf := dynamicinformer.NewFilteredDynamicInformer(client, gvr, namespace, resync,
		cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc}, nil)
	logger := klog.LoggerWithValues(klog.FromContext(ctx), "cluster", cluster, "namespace", namespace, "resource", gvr.String())
	go inf.Informer().RunWithContext(klog.NewContext(ctx, logger))
	return inf
}
