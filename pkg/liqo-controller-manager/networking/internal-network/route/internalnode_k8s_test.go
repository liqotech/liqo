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

package route

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	ipamv1alpha1 "github.com/liqotech/liqo/apis/ipam/v1alpha1"
	networkingv1beta1 "github.com/liqotech/liqo/apis/networking/v1beta1"
)

var _ = Describe("External CIDR IP route deduplication", func() {
	It("deduplicates duplicate IP addresses while preserving distinct routes", func() {
		internalNode := &networkingv1beta1.InternalNode{
			Spec: networkingv1beta1.InternalNodeSpec{
				Interface: networkingv1beta1.InternalNodeSpecInterface{
					Gateway: networkingv1beta1.InternalNodeSpecInterfaceGateway{Name: "gw0"},
					Node:    networkingv1beta1.InternalNodeSpecInterfaceNode{IP: "10.0.0.1"},
				},
			},
		}
		ips := []ipamv1alpha1.IP{
			{Spec: ipamv1alpha1.IPSpec{IP: "10.20.0.1"}},
			{Spec: ipamv1alpha1.IPSpec{IP: "10.20.0.2"}},
			{Spec: ipamv1alpha1.IPSpec{IP: "10.20.0.1"}},
			{Spec: ipamv1alpha1.IPSpec{IP: ""}},
		}

		routes := forgeRouteConfigurationExtCIDRRoutesIP(internalNode, ips)
		Expect(routes).To(HaveLen(2))
		Expect(string(*routes[0].Dst)).To(Equal("10.20.0.1/32"))
		Expect(string(*routes[1].Dst)).To(Equal("10.20.0.2/32"))
	})
})
