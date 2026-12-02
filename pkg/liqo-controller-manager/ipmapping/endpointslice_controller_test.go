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

package ipmapping

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	ipamv1alpha1 "github.com/liqotech/liqo/apis/ipam/v1alpha1"
)

var _ = Describe("EndpointSliceIPReconciler", func() {
	const (
		ipNamespace = "liqo"
		address     = "10.0.0.1"
		ipName      = "kubernetes-10-0-0-1"
	)

	var (
		ctx        context.Context
		scheme     *runtime.Scheme
		fakeClient client.Client
		reconciler *EndpointSliceIPReconciler
		req        = ctrl.Request{NamespacedName: types.NamespacedName{Namespace: kubernetesServiceNamespace, Name: kubernetesServiceName}}

		newEndpointSlice = func(addresses ...string) *discoveryv1.EndpointSlice {
			eps := &discoveryv1.EndpointSlice{
				ObjectMeta: metav1.ObjectMeta{
					Name:      kubernetesServiceName,
					Namespace: kubernetesServiceNamespace,
					Labels:    map[string]string{discoveryv1.LabelServiceName: kubernetesServiceName},
				},
				AddressType: discoveryv1.AddressTypeIPv4,
			}
			if len(addresses) > 0 {
				eps.Endpoints = []discoveryv1.Endpoint{{Addresses: addresses}}
			}
			return eps
		}

		getIP = func() (*ipamv1alpha1.IP, error) {
			var ip ipamv1alpha1.IP
			err := fakeClient.Get(ctx, types.NamespacedName{Namespace: ipNamespace, Name: ipName}, &ip)
			return &ip, err
		}

		setup = func(objs ...client.Object) {
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
			reconciler = &EndpointSliceIPReconciler{Client: fakeClient, Scheme: scheme, ipNamespace: ipNamespace}
		}
	)

	BeforeEach(func() {
		ctx = context.Background()
		scheme = runtime.NewScheme()
		Expect(discoveryv1.AddToScheme(scheme)).To(Succeed())
		Expect(ipamv1alpha1.AddToScheme(scheme)).To(Succeed())
	})

	It("creates the IP for an address of the EndpointSlice", func() {
		setup(newEndpointSlice(address))

		res, err := reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(Equal(ctrl.Result{}))

		ip, err := getIP()
		Expect(err).NotTo(HaveOccurred())
		Expect(string(ip.Spec.IP)).To(Equal(address))
	})

	It("deletes the IP when the address is gone from the EndpointSlice", func() {
		setup(newEndpointSlice(address))
		_, err := reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		eps := newEndpointSlice()
		Expect(fakeClient.Get(ctx, req.NamespacedName, eps)).To(Succeed())
		eps.Endpoints = nil
		Expect(fakeClient.Update(ctx, eps)).To(Succeed())

		_, err = reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = getIP()
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("re-creates the IP of an address that came back while its IP was still terminating", func() {
		terminating := &ipamv1alpha1.IP{
			ObjectMeta: metav1.ObjectMeta{
				Name:              ipName,
				Namespace:         ipNamespace,
				DeletionTimestamp: &metav1.Time{Time: metav1.Now().Time},
				Finalizers:        []string{"test.liqo.io/finalizer"},
			},
		}
		setup(newEndpointSlice(address), terminating)

		By("waiting while the old IP is still being deleted")
		res, err := reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(terminatingIPRequeue))
		ip, err := getIP()
		Expect(err).NotTo(HaveOccurred())
		Expect(ip.DeletionTimestamp.IsZero()).To(BeFalse())

		By("re-creating it once the deletion completed")
		ip.Finalizers = nil
		Expect(fakeClient.Update(ctx, ip)).To(Succeed())
		_, err = getIP()
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		res, err = reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(Equal(ctrl.Result{}))
		ip, err = getIP()
		Expect(err).NotTo(HaveOccurred())
		Expect(ip.DeletionTimestamp.IsZero()).To(BeTrue())
		Expect(string(ip.Spec.IP)).To(Equal(address))
	})
})
