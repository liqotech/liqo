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

package exposition_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	netv1 "k8s.io/api/networking/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"k8s.io/utils/trace"

	offloadingv1beta1 "github.com/liqotech/liqo/apis/offloading/v1beta1"
	"github.com/liqotech/liqo/cmd/virtual-kubelet/root"
	liqoclient "github.com/liqotech/liqo/pkg/client/clientset/versioned"
	liqoclientfake "github.com/liqotech/liqo/pkg/client/clientset/versioned/fake"
	liqoinformers "github.com/liqotech/liqo/pkg/client/informers/externalversions"
	"github.com/liqotech/liqo/pkg/consts"
	. "github.com/liqotech/liqo/pkg/utils/testutil"
	"github.com/liqotech/liqo/pkg/virtualKubelet/forge"
	"github.com/liqotech/liqo/pkg/virtualKubelet/reflection/exposition"
	"github.com/liqotech/liqo/pkg/virtualKubelet/reflection/manager"
	"github.com/liqotech/liqo/pkg/virtualKubelet/reflection/options"
	"github.com/liqotech/liqo/pkg/virtualKubelet/reflection/resources"
)

var _ = Describe("Ingress Reflection Tests", func() {
	Describe("the NewIngressReflector function", func() {
		It("should not return a nil reflector", func() {
			reflectorConfig := offloadingv1beta1.ReflectorConfig{
				NumWorkers: 1,
				Type:       root.DefaultReflectorsTypes[resources.Ingress],
			}
			Expect(exposition.NewIngressReflector(&reflectorConfig, false, "")).ToNot(BeNil())
		})
	})

	Describe("ingress handling", func() {
		const IngressName = "name"

		var (
			reflector      manager.NamespacedReflector
			reflectionType offloadingv1beta1.ReflectionType

			local, remote netv1.Ingress
			err           error

			liqoClient liqoclient.Interface
		)

		GetIngress := func(namespace string) *netv1.Ingress {
			ing, erring := client.NetworkingV1().Ingresses(namespace).Get(ctx, IngressName, metav1.GetOptions{})
			Expect(erring).ToNot(HaveOccurred())
			return ing
		}

		CreateIngress := func(ing *netv1.Ingress) *netv1.Ingress {
			ing, erring := client.NetworkingV1().Ingresses(ing.GetNamespace()).Create(ctx, ing, metav1.CreateOptions{})
			Expect(erring).ToNot(HaveOccurred())
			return ing
		}

		ForgeIngressSpec := func(ing *netv1.Ingress) *netv1.Ingress {
			ing.Spec.DefaultBackend = &netv1.IngressBackend{
				Service: &netv1.IngressServiceBackend{
					Name: "default-backend",
					Port: netv1.ServiceBackendPort{
						Number: 80,
					},
				},
			}

			return ing
		}

		WhenBodyRemoteShouldNotExist := func(createRemote bool) func() {
			return func() {
				BeforeEach(func() {
					if createRemote {
						remote.SetLabels(forge.ReflectionLabels())
						ForgeIngressSpec(&remote)
						CreateIngress(&remote)
					}
				})

				It("should succeed", func() { Expect(err).ToNot(HaveOccurred()) })
				It("the remote object should not be present", func() {
					_, err = client.NetworkingV1().Ingresses(RemoteNamespace).Get(ctx, IngressName, metav1.GetOptions{})
					Expect(err).To(BeNotFound())
				})
			}
		}

		BeforeEach(func() {
			liqoClient = liqoclientfake.NewClientset()
			local = netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: IngressName, Namespace: LocalNamespace}}
			remote = netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: IngressName, Namespace: RemoteNamespace}}
			reflectionType = root.DefaultReflectorsTypes[resources.Ingress]
		})

		AfterEach(func() {
			Expect(client.NetworkingV1().Ingresses(LocalNamespace).Delete(ctx, IngressName, metav1.DeleteOptions{})).To(
				Or(BeNil(), WithTransform(kerrors.IsNotFound, BeTrue())))
			Expect(client.NetworkingV1().Ingresses(RemoteNamespace).Delete(ctx, IngressName, metav1.DeleteOptions{})).To(
				Or(BeNil(), WithTransform(kerrors.IsNotFound, BeTrue())))
		})

		JustBeforeEach(func() {
			factory := informers.NewSharedInformerFactory(client, 10*time.Hour)
			liqoFactory := liqoinformers.NewSharedInformerFactory(liqoClient, 10*time.Hour)
			reflector = exposition.NewNamespacedIngressReflector(false, "")(options.NewNamespaced().
				WithLocal(LocalNamespace, client, factory).
				WithLiqoLocal(liqoClient, liqoFactory).
				WithRemote(RemoteNamespace, client, factory).
				WithLiqoRemote(liqoClient, liqoFactory).
				WithHandlerFactory(FakeEventHandler).
				WithEventBroadcaster(record.NewBroadcaster()).
				WithReflectionType(reflectionType).
				WithForgingOpts(FakeForgingOpts()))

			factory.Start(ctx.Done())
			factory.WaitForCacheSync(ctx.Done())

			err = reflector.Handle(trace.ContextWithTrace(ctx, trace.New("Ingress")), IngressName)
		})

		When("the local object does not exist", func() {
			When("the remote object does not exist", WhenBodyRemoteShouldNotExist(false))
			When("the remote object does exist", WhenBodyRemoteShouldNotExist(true))
		})

		When("the local object does exist", func() {
			BeforeEach(func() {
				local.SetLabels(map[string]string{"foo": "bar", FakeNotReflectedLabelKey: "true"})
				local.SetAnnotations(map[string]string{"bar": "baz", FakeNotReflectedAnnotKey: "true"})
				ForgeIngressSpec(&local)
				CreateIngress(&local)
			})

			When("the remote object does not exist", func() {
				It("should succeed", func() { Expect(err).ToNot(HaveOccurred()) })
				It("the metadata should have been correctly replicated to the remote object", func() {
					remoteAfter := GetIngress(RemoteNamespace)
					Expect(remoteAfter.Labels).To(HaveKeyWithValue(forge.LiqoOriginClusterIDKey, LocalClusterID))
					Expect(remoteAfter.Labels).To(HaveKeyWithValue(forge.LiqoDestinationClusterIDKey, RemoteClusterID))
					Expect(remoteAfter.Labels).To(HaveKeyWithValue("foo", "bar"))
					Expect(remoteAfter.Labels).ToNot(HaveKey(FakeNotReflectedLabelKey))
					Expect(remoteAfter.Annotations).To(HaveKeyWithValue("bar", "baz"))
					Expect(remoteAfter.Annotations).ToNot(HaveKey(FakeNotReflectedAnnotKey))
				})
				It("the spec should have been correctly replicated to the remote object", func() {
					remoteAfter := GetIngress(RemoteNamespace)
					// Here, we assert only a single field, as already tested in the forge package.
					Expect(remoteAfter.Spec.DefaultBackend).ToNot(BeNil())
				})
			})

			When("the remote object already exists", func() {
				BeforeEach(func() {
					remote.SetLabels(labels.Merge(forge.ReflectionLabels(), map[string]string{FakeNotReflectedLabelKey: "true"}))
					remote.SetAnnotations(map[string]string{"bar": "previous", "existing": "existing", FakeNotReflectedAnnotKey: "true"})
					ForgeIngressSpec(&remote)
					CreateIngress(&remote)
				})

				It("should succeed", func() { Expect(err).ToNot(HaveOccurred()) })
				It("the metadata should have been correctly replicated to the remote object", func() {
					remoteAfter := GetIngress(RemoteNamespace)
					Expect(remoteAfter.Labels).To(HaveKeyWithValue(forge.LiqoOriginClusterIDKey, LocalClusterID))
					Expect(remoteAfter.Labels).To(HaveKeyWithValue(forge.LiqoDestinationClusterIDKey, RemoteClusterID))
					Expect(remoteAfter.Labels).To(HaveKeyWithValue("foo", "bar"))
					Expect(remoteAfter.Labels).To(HaveKey(FakeNotReflectedLabelKey))
					Expect(remoteAfter.Annotations).To(HaveKeyWithValue("bar", "baz"))
					Expect(remoteAfter.Annotations).To(HaveKeyWithValue("existing", "existing"))
					Expect(remoteAfter.Annotations).To(HaveKey(FakeNotReflectedAnnotKey))
				})
				It("the spec should have been correctly replicated to the remote object", func() {
					remoteAfter := GetIngress(RemoteNamespace)
					// Here, we assert only a single field, as already tested in the forge package.
					Expect(remoteAfter.Spec.DefaultBackend).ToNot(BeNil())
				})
			})

			When("the remote object already exists, but is not managed by the reflection", func() {
				var remoteBefore *netv1.Ingress

				BeforeEach(func() {
					ForgeIngressSpec(&remote)
					remoteBefore = CreateIngress(&remote)
				})

				It("should succeed", func() { Expect(err).ToNot(HaveOccurred()) })
				It("the remote object should be unmodified", func() {
					remoteAfter := GetIngress(RemoteNamespace)
					Expect(remoteAfter).To(Equal(remoteBefore))
				})
			})
		})

		When("the local object does exist, but has the skip annotation", func() {
			BeforeEach(func() {
				local.SetAnnotations(map[string]string{consts.SkipReflectionAnnotationKey: "whatever"})
				ForgeIngressSpec(&local)
				CreateIngress(&local)
			})

			When("the remote object does not exist", WhenBodyRemoteShouldNotExist(false))
			When("the remote object does exist", WhenBodyRemoteShouldNotExist(true))
		})

		When("the reflection type is AllowList", func() {
			BeforeEach(func() {
				reflectionType = offloadingv1beta1.AllowList
			})

			When("the local object does exist, but does not have the allow annotation", func() {
				BeforeEach(func() {
					ForgeIngressSpec(&local)
					CreateIngress(&local)
				})

				When("the remote object does not exist", WhenBodyRemoteShouldNotExist(false))
				When("the remote object does exist", WhenBodyRemoteShouldNotExist(true))
			})

			When("the local object does exist, and does have the allow annotation", func() {
				BeforeEach(func() {
					local.SetAnnotations(map[string]string{consts.AllowReflectionAnnotationKey: "whatever"})
					ForgeIngressSpec(&local)
					CreateIngress(&local)
				})

				It("should succeed", func() { Expect(err).ToNot(HaveOccurred()) })
				It("the remote object should be present", func() {
					remoteAfter := GetIngress(RemoteNamespace)
					Expect(remoteAfter).ToNot(BeNil())
				})
			})
		})

		Describe("ShadowIngressStatus handling", func() {
			var shadowName string

			GetShadow := func() (*offloadingv1beta1.ShadowIngressStatus, error) {
				return liqoClient.OffloadingV1beta1().ShadowIngressStatuses(LocalNamespace).Get(ctx, shadowName, metav1.GetOptions{})
			}

			// CreateStaleShadow creates a ShadowIngressStatus with an outdated load balancer status.
			CreateStaleShadow := func() {
				_, errc := liqoClient.OffloadingV1beta1().ShadowIngressStatuses(LocalNamespace).Create(ctx,
					&offloadingv1beta1.ShadowIngressStatus{
						ObjectMeta: metav1.ObjectMeta{Name: shadowName, Namespace: LocalNamespace, Labels: map[string]string{
							forge.LiqoOriginClusterIDKey:                  RemoteClusterID,
							consts.ShadowIngressStatusIngressNameLabelKey: IngressName,
						}},
						Spec: offloadingv1beta1.ShadowIngressStatusSpec{
							IngressName: IngressName,
							ClusterID:   RemoteClusterID,
							LoadBalancer: netv1.IngressLoadBalancerStatus{
								Ingress: []netv1.IngressLoadBalancerIngress{{IP: "10.0.0.1"}},
							},
						},
					}, metav1.CreateOptions{})
				Expect(errc).ToNot(HaveOccurred())
			}

			// CreateRemoteWithStatus creates the reflected remote ingress, with the given load balancer IPs in its status.
			CreateRemoteWithStatus := func(ips ...string) {
				remote.SetLabels(forge.ReflectionLabels())
				ForgeIngressSpec(&remote)
				created := CreateIngress(&remote)
				for _, ip := range ips {
					created.Status.LoadBalancer.Ingress = append(created.Status.LoadBalancer.Ingress, netv1.IngressLoadBalancerIngress{IP: ip})
				}
				_, erru := client.NetworkingV1().Ingresses(RemoteNamespace).UpdateStatus(ctx, created, metav1.UpdateOptions{})
				Expect(erru).ToNot(HaveOccurred())
			}

			BeforeEach(func() {
				// Server side apply of liqo resources requires a real API server.
				liqoClient = liqoEnvClient
				shadowName = forge.ShadowIngressStatusName(IngressName)
			})

			AfterEach(func() {
				Expect(liqoEnvClient.OffloadingV1beta1().ShadowIngressStatuses(LocalNamespace).Delete(ctx, shadowName, metav1.DeleteOptions{})).To(
					Or(BeNil(), WithTransform(kerrors.IsNotFound, BeTrue())))
			})

			When("the local object belongs to the liqo ingress class", func() {
				BeforeEach(func() {
					local.Spec.IngressClassName = ptr.To(forge.LiqoIngressClassName)
					ForgeIngressSpec(&local)
					CreateIngress(&local)
				})

				When("the remote object has a load balancer status", func() {
					BeforeEach(func() { CreateRemoteWithStatus("1.2.3.4", "5.6.7.8") })

					It("should succeed", func() { Expect(err).ToNot(HaveOccurred()) })
					It("should create the ShadowIngressStatus", func() {
						shadow, errg := GetShadow()
						Expect(errg).ToNot(HaveOccurred())
						Expect(shadow.Labels).To(HaveKeyWithValue(forge.LiqoOriginClusterIDKey, RemoteClusterID))
						Expect(shadow.Labels).To(HaveKeyWithValue(consts.ShadowIngressStatusIngressNameLabelKey, IngressName))
						Expect(shadow.Spec.IngressName).To(Equal(IngressName))
						Expect(shadow.Spec.ClusterID).To(Equal(RemoteClusterID))
						Expect(shadow.Spec.LoadBalancer.Ingress).To(ConsistOf(
							netv1.IngressLoadBalancerIngress{IP: "1.2.3.4"}, netv1.IngressLoadBalancerIngress{IP: "5.6.7.8"}))
						Expect(shadow.OwnerReferences).To(HaveLen(1))
						Expect(shadow.OwnerReferences[0].Kind).To(Equal("Node"))
						Expect(shadow.OwnerReferences[0].Name).To(Equal(LiqoNodeName))
						Expect(shadow.OwnerReferences[0].UID).ToNot(BeEmpty())
					})

					When("the ShadowIngressStatus already exists with an outdated status", func() {
						BeforeEach(CreateStaleShadow)

						It("should succeed", func() { Expect(err).ToNot(HaveOccurred()) })
						It("should update the ShadowIngressStatus", func() {
							shadow, errg := GetShadow()
							Expect(errg).ToNot(HaveOccurred())
							Expect(shadow.Spec.LoadBalancer.Ingress).To(ConsistOf(
								netv1.IngressLoadBalancerIngress{IP: "1.2.3.4"}, netv1.IngressLoadBalancerIngress{IP: "5.6.7.8"}))
						})
					})
				})

				When("the remote object has no load balancer status", func() {
					BeforeEach(func() {
						CreateRemoteWithStatus()
						CreateStaleShadow()
					})

					It("should succeed", func() { Expect(err).ToNot(HaveOccurred()) })
					It("should delete the ShadowIngressStatus", func() {
						_, errg := GetShadow()
						Expect(errg).To(BeNotFound())
					})
				})
			})

			When("the local object does not belong to the liqo ingress class", func() {
				BeforeEach(func() {
					ForgeIngressSpec(&local)
					CreateIngress(&local)
					CreateRemoteWithStatus("1.2.3.4")
					CreateStaleShadow()
				})

				It("should succeed", func() { Expect(err).ToNot(HaveOccurred()) })
				It("should delete the ShadowIngressStatus", func() {
					_, errg := GetShadow()
					Expect(errg).To(BeNotFound())
				})
			})

			When("the local object does not exist", func() {
				BeforeEach(CreateStaleShadow)

				It("should succeed", func() { Expect(err).ToNot(HaveOccurred()) })
				It("should delete the ShadowIngressStatus", func() {
					_, errg := GetShadow()
					Expect(errg).To(BeNotFound())
				})
			})
		})
	})
})
