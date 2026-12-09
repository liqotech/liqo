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

package custom_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	restfake "k8s.io/client-go/rest/fake"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/record"
	metricsv1beta1 "k8s.io/metrics/pkg/client/clientset/versioned/typed/metrics/v1beta1"

	offloadingv1beta1 "github.com/liqotech/liqo/apis/offloading/v1beta1"
	liqofake "github.com/liqotech/liqo/pkg/client/clientset/versioned/fake"
	"github.com/liqotech/liqo/pkg/consts"
	"github.com/liqotech/liqo/pkg/leaderelection"
	"github.com/liqotech/liqo/pkg/utils/testutil"
	"github.com/liqotech/liqo/pkg/virtualKubelet/forge"
	"github.com/liqotech/liqo/pkg/virtualKubelet/reflection/custom"
	"github.com/liqotech/liqo/pkg/virtualKubelet/reflection/manager"
	"github.com/liqotech/liqo/pkg/virtualKubelet/reflection/workload"
)

const recoveryTimeout = 20 * time.Second // Includes client-go's jittered LIST retry backoff.

func newLiqoClient() *liqofake.Clientset {
	return liqofake.NewSimpleClientset() //nolint:staticcheck // Liqo does not generate the apply configurations needed for NewClientset.
}

// Use the production leader-only workers. Their only election dependency is a
// lease, for which an empty, acquirable Lease suffices; no network is involved.
func electTestLeader(eb record.EventBroadcaster) {
	transport := restfake.CreateHTTPClient(func(*http.Request) (*http.Response, error) {
		const lease = `{"apiVersion":"coordination.k8s.io/v1","kind":"Lease","metadata":{"name":"vk","namespace":"test"}}`
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(lease))}, nil
	}).Transport
	elector, err := leaderelection.Init(&leaderelection.Opts{
		PodInfo: leaderelection.PodInfo{PodName: "vk", Namespace: "test"}, LeaderElectorName: "vk",
		LeaseDuration: time.Minute, RenewDeadline: 30 * time.Second, RetryPeriod: 5 * time.Second,
	}, &rest.Config{Host: "https://fake.invalid", Transport: transport}, eb)
	Expect(err).NotTo(HaveOccurred())
	electionCtx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); elector.Run(electionCtx) }()
	DeferCleanup(func() {
		stop()
		Eventually(done, recoveryTimeout).Should(BeClosed())
	})
	Eventually(leaderelection.IsLeader, recoveryTimeout).Should(BeTrue())
}

var _ = DescribeTable("Custom resource namespace readiness and RBAC recovery",
	func(optional, denyLocal bool) {
		const localA, remoteA, localB, remoteB = "tenant-a", "offloaded-a", "tenant-b", "offloaded-b"
		const podName, orphanName = "offloaded-pod", "remote-only"
		gadgets := gvr.GroupVersion().WithResource("gadgets")
		listKinds := map[schema.GroupVersionResource]string{gvr: "WidgetList", gadgets: "GadgetList"}

		// All CR keys exist before the manager starts. In B, either the local
		// creation key or the remote cleanup key is available only on the healthy
		// side, so recovery cannot depend on a new ADD from the denied side.
		gadget := newWidget(localB, nil, nil, nil, nil)
		gadget.SetKind("Gadget")
		local := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, gadget,
			newWidget(localA, nil, nil, nil, nil), newWidget(localB, nil, nil, nil, nil))
		orphan := newWidget(remoteB, forge.ReflectionLabels(), nil, nil, nil)
		orphan.SetName(orphanName)
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, orphan)
		for _, resource := range []schema.GroupVersionResource{gvr, gadgets} {
			registerApplyEmulation(remote, resource)
		}
		// Every expected apply creates a missing twin. Reapplying it is a
		// no-op, not a new update event as it would be in the fake tracker.
		remote.PrependReactor("patch", "*", func(a clienttesting.Action) (bool, runtime.Object, error) {
			obj, err := remote.Tracker().Get(a.GetResource(), a.GetNamespace(), a.(clienttesting.PatchAction).GetName())
			return err == nil, obj, nil
		})

		deniedClient, deniedNS := remote, remoteB
		if denyLocal {
			deniedClient, deniedNS = local, localB
		}
		var granted, listAllowed atomic.Bool
		var listDenials, earlyWrites atomic.Int32
		forbidden := kerrors.NewForbidden(gvr.GroupResource(), "", errors.New("list/watch is not granted in tenant B"))
		deniedClient.PrependReactor("list", gvr.Resource, func(a clienttesting.Action) (bool, runtime.Object, error) {
			if a.GetNamespace() == deniedNS {
				if !granted.Load() {
					listDenials.Add(1)
					return true, nil, forbidden
				}
				listAllowed.Store(true)
			}
			return false, nil, nil
		})
		deniedClient.PrependWatchReactor(gvr.Resource, func(a clienttesting.Action) (bool, watch.Interface, error) {
			if a.GetNamespace() == deniedNS && !granted.Load() {
				return true, nil, forbidden
			}
			return false, nil, nil
		})
		for _, cl := range []*dynamicfake.FakeDynamicClient{local, remote} {
			cl.PrependReactor("*", gvr.Resource, func(a clienttesting.Action) (bool, runtime.Object, error) {
				switch a.GetVerb() {
				case "create", "patch", "update", "delete", "delete-collection":
					if (a.GetNamespace() == localB || a.GetNamespace() == remoteB) && !listAllowed.Load() {
						earlyWrites.Add(1)
					}
				}
				return false, nil, nil
			})
		}

		eb := record.NewBroadcaster()
		DeferCleanup(eb.Shutdown)
		electTestLeader(eb)
		localCore, remoteLiqo := kubefake.NewClientset(), newLiqoClient()
		cfg := offloadingv1beta1.CustomResourceReflectorConfig{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource,
			ReflectorConfig: offloadingv1beta1.ReflectorConfig{NumWorkers: 1, Type: offloadingv1beta1.DenyList}}
		otherCfg := cfg
		otherCfg.Resource = gadgets.Resource
		cfg.Optional = optional
		mgr := manager.New(localCore, kubefake.NewClientset(), newLiqoClient(), remoteLiqo, local, remote, 0, eb, nil).
			With(custom.NewCustomResourceReflector(&cfg, false)).
			With(custom.NewCustomResourceReflector(&otherCfg, false)).
			With(workload.NewPodReflector(nil, func(string) metricsv1beta1.PodMetricsInterface { return nil },
				&workload.PodReflectorConfig{APIServerSupport: forge.APIServerSupportDisabled}, &cfg.ReflectorConfig))
		mgrCtx, stop := context.WithCancel(context.Background())
		DeferCleanup(stop)
		mgr.Start(mgrCtx)
		mgr.StartNamespace(localA, remoteA)
		mgr.StartNamespace(localB, remoteB)
		// The fake tracker has no watch history. Wait for the watch to be
		// registered before creating pods; real API servers replay from the LIST RV.
		Eventually(func() bool {
			return slices.ContainsFunc(localCore.Actions(), func(a clienttesting.Action) bool { return a.Matches("watch", "pods") })
		}, recoveryTimeout).Should(BeTrue())
		for _, ns := range []string{localA, localB} {
			_, err := localCore.CoreV1().Pods(ns).Create(mgrCtx, &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: ns, Labels: map[string]string{consts.LocalPodLabelKey: consts.LocalPodLabelValue}},
				Spec:       corev1.PodSpec{NodeName: LiqoNodeName, Containers: []corev1.Container{{Name: "main", Image: "example"}}},
			}, metav1.CreateOptions{})
			Expect(err).NotTo(HaveOccurred())
		}

		twin := func(resource schema.GroupVersionResource, ns, name string) error {
			_, err := remote.Tracker().Get(resource, ns, name)
			return err
		}
		shadowPod := func(ns string) error {
			_, err := remoteLiqo.OffloadingV1beta1().ShadowPods(ns).Get(mgrCtx, podName, metav1.GetOptions{})
			return err
		}
		Eventually(twin, recoveryTimeout).WithArguments(gvr, remoteA, WidgetName).Should(Succeed())
		Eventually(shadowPod, recoveryTimeout).WithArguments(remoteA).Should(Succeed())
		Eventually(listDenials.Load, recoveryTimeout).Should(BeNumerically(">=", 2), "the denied LIST must be retried")
		if optional {
			Eventually(shadowPod, recoveryTimeout).WithArguments(remoteB).Should(Succeed())
			Eventually(twin, recoveryTimeout).WithArguments(gadgets, remoteB, WidgetName).Should(Succeed())
		} else {
			Expect(shadowPod(remoteB)).To(testutil.BeNotFound(), "a required informer must gate pods in B")
			Expect(twin(gadgets, remoteB, WidgetName)).To(testutil.BeNotFound(), "the same barrier must gate other GVRs in B")
		}
		Expect(twin(gvr, remoteB, WidgetName)).To(testutil.BeNotFound())
		Expect(twin(gvr, remoteB, orphanName)).To(Succeed())

		// Only change RBAC. No restart, synthetic update, resync or enqueue.
		granted.Store(true)
		Eventually(twin, recoveryTimeout).WithArguments(gvr, remoteB, WidgetName).Should(Succeed())
		Eventually(twin, recoveryTimeout).WithArguments(gvr, remoteB, orphanName).Should(testutil.BeNotFound())
		Eventually(shadowPod, recoveryTimeout).WithArguments(remoteB).Should(Succeed())
		Eventually(twin, recoveryTimeout).WithArguments(gadgets, remoteB, WidgetName).Should(Succeed())
		Expect(earlyWrites.Load()).To(BeZero(), "neither client may mutate widgets before the denied LIST can succeed")

		// The replay must also transition into a working watch, not a one-off reconciliation.
		Eventually(func() bool {
			return slices.ContainsFunc(local.Actions(), func(a clienttesting.Action) bool {
				return a.Matches("watch", gvr.Resource) && a.GetNamespace() == localB
			})
		}, recoveryTimeout).Should(BeTrue())
		fresh := newWidget(localB, nil, nil, nil, nil)
		fresh.SetName("after-grant")
		_, err := local.Resource(gvr).Namespace(localB).Create(mgrCtx, fresh, metav1.CreateOptions{})
		Expect(err).NotTo(HaveOccurred())
		Eventually(twin, recoveryTimeout).WithArguments(gvr, remoteB, fresh.GetName()).Should(Succeed())
	},
	Entry("isolates an optional local LIST denial to its GVR and namespace", true, true),
	Entry("isolates an optional remote LIST denial to its GVR and namespace", true, false),
	Entry("keeps the affected namespace gated by default", false, false),
)
