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

package ipctrl

import (
	"context"
	"testing"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	ipamv1alpha1 "github.com/liqotech/liqo/apis/ipam/v1alpha1"
	networkingv1beta1 "github.com/liqotech/liqo/apis/networking/v1beta1"
)

// podIP returns an IP without a service template, as created for an offloaded pod.
func podIP() *ipamv1alpha1.IP {
	return &ipamv1alpha1.IP{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "demo", UID: "ip-uid"},
		Spec:       ipamv1alpha1.IPSpec{IP: networkingv1beta1.IP("10.0.0.10")},
	}
}

func newExpositionTestReconciler(g *WithT, ip *ipamv1alpha1.IP, controlled bool) *IPReconciler {
	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(Succeed())
	g.Expect(discoveryv1.AddToScheme(scheme)).To(Succeed())
	g.Expect(ipamv1alpha1.AddToScheme(scheme)).To(Succeed())

	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: ip.Name, Namespace: ip.Namespace}}
	eps := &discoveryv1.EndpointSlice{
		ObjectMeta:  metav1.ObjectMeta{Name: ip.Name, Namespace: ip.Namespace},
		AddressType: discoveryv1.AddressTypeIPv4,
	}
	if controlled {
		g.Expect(controllerutil.SetControllerReference(ip, svc, scheme)).To(Succeed())
		g.Expect(controllerutil.SetControllerReference(ip, eps, scheme)).To(Succeed())
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ip, svc, eps).Build()
	return &IPReconciler{Client: cl, Scheme: scheme}
}

func expectServiceAndEndpointSlice(ctx context.Context, g *WithT, cl client.Client, ip *ipamv1alpha1.IP, present bool) {
	for _, obj := range []client.Object{&corev1.Service{}, &discoveryv1.EndpointSlice{}} {
		err := cl.Get(ctx, client.ObjectKeyFromObject(ip), obj)
		if present {
			g.Expect(err).ToNot(HaveOccurred())
		} else {
			g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
		}
	}
}

func TestHandleAssociatedServiceKeepsResourcesNotControlledByIP(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	ip := podIP()
	r := newExpositionTestReconciler(g, ip, false)

	g.Expect(r.handleAssociatedService(ctx, ip)).To(Succeed())
	expectServiceAndEndpointSlice(ctx, g, r.Client, ip, true)
}

func TestHandleAssociatedServiceDeletesResourcesControlledByIP(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	ip := podIP()
	r := newExpositionTestReconciler(g, ip, true)

	g.Expect(r.handleAssociatedService(ctx, ip)).To(Succeed())
	expectServiceAndEndpointSlice(ctx, g, r.Client, ip, false)
}

func TestEnsureAssociatedServiceAbsenceKeepsResourcesNotControlledByIP(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	ip := podIP()
	r := newExpositionTestReconciler(g, ip, false)

	g.Expect(r.ensureAssociatedServiceAbsence(ctx, ip)).To(Succeed())
	expectServiceAndEndpointSlice(ctx, g, r.Client, ip, true)
}

func TestEnsureAssociatedServiceAbsenceDeletesResourcesControlledByIP(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	ip := podIP()
	r := newExpositionTestReconciler(g, ip, true)

	g.Expect(r.ensureAssociatedServiceAbsence(ctx, ip)).To(Succeed())
	expectServiceAndEndpointSlice(ctx, g, r.Client, ip, false)
}
