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

package exposition

import (
	"context"
	"fmt"
	"net"
	"reflect"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	corev1listers "k8s.io/client-go/listers/core/v1"
	discoveryv1listers "k8s.io/client-go/listers/discovery/v1"
	"k8s.io/klog/v2"
	"k8s.io/utils/trace"
	"sigs.k8s.io/controller-runtime/pkg/client"

	offloadingv1beta1 "github.com/liqotech/liqo/apis/offloading/v1beta1"
	offloadingv1beta1clients "github.com/liqotech/liqo/pkg/client/clientset/versioned/typed/offloading/v1beta1"
	ipamv1alpha1listers "github.com/liqotech/liqo/pkg/client/listers/ipam/v1alpha1"
	offloadingv1beta1listers "github.com/liqotech/liqo/pkg/client/listers/offloading/v1beta1"
	consts "github.com/liqotech/liqo/pkg/consts"
	"github.com/liqotech/liqo/pkg/utils"
	"github.com/liqotech/liqo/pkg/utils/directconnection"
	getters "github.com/liqotech/liqo/pkg/utils/getters"
	ipamutils "github.com/liqotech/liqo/pkg/utils/ipam"
	"github.com/liqotech/liqo/pkg/virtualKubelet/forge"
	"github.com/liqotech/liqo/pkg/virtualKubelet/reflection/generic"
	"github.com/liqotech/liqo/pkg/virtualKubelet/reflection/manager"
	"github.com/liqotech/liqo/pkg/virtualKubelet/reflection/options"
)

var _ manager.NamespacedReflector = (*NamespacedEndpointSliceReflector)(nil)

const (
	// EndpointSliceReflectorName -> The name associated with the EndpointSlice reflector.
	EndpointSliceReflectorName = "EndpointSlice"
	maxAnnotationSize          = 256 * 1024 // 256 KiB
)

// NamespacedEndpointSliceReflector manages the EndpointSlice reflection for a given pair of local and remote namespaces.
type NamespacedEndpointSliceReflector struct {
	generic.NamespacedReflector

	localNodeClient                  corev1listers.NodeLister
	localServices                    corev1listers.ServiceNamespaceLister
	localEndpointSlices              discoveryv1listers.EndpointSliceNamespaceLister
	remoteShadowEndpointSlices       offloadingv1beta1listers.ShadowEndpointSliceNamespaceLister
	remoteShadowEndpointSlicesClient offloadingv1beta1clients.ShadowEndpointSliceInterface
	localIPs                         ipamv1alpha1listers.IPNamespaceLister

	localPodCIDRs []*net.IPNet

	translations sync.Map
}

// NewEndpointSliceReflector returns a new EndpointSliceReflector instance.
func NewEndpointSliceReflector(localPodCIDRs []string, reflectorConfig *offloadingv1beta1.ReflectorConfig) manager.Reflector {
	return generic.NewReflector(EndpointSliceReflectorName, NewNamespacedEndpointSliceReflector(localPodCIDRs),
		generic.WithoutFallback(), reflectorConfig.NumWorkers, reflectorConfig.Type, generic.ConcurrencyModeLeader)
}

// NewNamespacedEndpointSliceReflector returns a function generating NamespacedEndpointSliceReflector instances.
func NewNamespacedEndpointSliceReflector(localPodCIDRs []string) func(*options.NamespacedOpts) manager.NamespacedReflector {
	return func(opts *options.NamespacedOpts) manager.NamespacedReflector {
		localNode := opts.LocalFactory.Core().V1().Nodes()
		localServices := opts.LocalFactory.Core().V1().Services()
		localEndpointSlices := opts.LocalFactory.Discovery().V1().EndpointSlices()
		localIPs := opts.LocalLiqoFactory.Ipam().V1alpha1().IPs()
		remoteShadow := opts.RemoteLiqoFactory.Offloading().V1beta1().ShadowEndpointSlices()

		_, err := localEndpointSlices.Informer().AddEventHandler(opts.HandlerFactory(generic.NamespacedKeyer(opts.LocalNamespace)))
		utilruntime.Must(err)
		_, err = remoteShadow.Informer().AddEventHandler(opts.HandlerFactory(func(obj metav1.Object) []types.NamespacedName {
			name := obj.GetName()
			// Map indirect ShadowEndpointSlice changes back to their parent EPS name so that
			// Handle(parentName) is called and manages both objects consistently.
			if obj.GetLabels()[forge.IndirectEndpointSliceLabelKey] == forge.IndirectEndpointSliceLabelValue {
				name = strings.TrimSuffix(name, forge.IndirectEndpointSliceSuffix)
			}
			return []types.NamespacedName{{Namespace: opts.LocalNamespace, Name: name}}
		}))
		utilruntime.Must(err)

		podCIDRs := make([]*net.IPNet, 0, len(localPodCIDRs))
		for i := range localPodCIDRs {
			_, podCIDR, err := net.ParseCIDR(localPodCIDRs[i])
			utilruntime.Must(err)
			podCIDRs = append(podCIDRs, podCIDR)
		}

		ner := &NamespacedEndpointSliceReflector{
			NamespacedReflector:              generic.NewNamespacedReflector(opts, EndpointSliceReflectorName),
			localNodeClient:                  localNode.Lister(),
			localServices:                    localServices.Lister().Services(opts.LocalNamespace),
			localEndpointSlices:              localEndpointSlices.Lister().EndpointSlices(opts.LocalNamespace),
			remoteShadowEndpointSlices:       remoteShadow.Lister().ShadowEndpointSlices(opts.RemoteNamespace),
			remoteShadowEndpointSlicesClient: opts.RemoteLiqoClient.OffloadingV1beta1().ShadowEndpointSlices(opts.RemoteNamespace),
			localIPs:                         localIPs.Lister().IPs(opts.LocalNamespace),
			localPodCIDRs:                    podCIDRs,
		}

		// Enqueue all existing remote EndpointSlices in case the local Service has the "skip-reflection" annotation, to ensure they are also deleted.
		_, err = localServices.Informer().AddEventHandler(opts.HandlerFactory(ner.ServiceToEndpointSlicesKeyer))
		utilruntime.Must(err)

		return ner
	}
}

// Handle reconciles endpointslice objects.
func (ner *NamespacedEndpointSliceReflector) Handle(ctx context.Context, name string) error {
	tracer := trace.FromContext(ctx)

	// Skip the kubernetes service, as meaningless to reflect.
	if ner.LocalNamespace() == corev1.NamespaceDefault && name == kubernetesServiceName {
		klog.V(4).Infof("Skipping reflection of local EndpointSlice %q as blacklisted", ner.LocalRef(name))
		return nil
	}

	// Retrieve the local and remote objects (only not found errors can occur).
	klog.V(4).Infof("Handling reflection of local EndpointSlice %q (remote: %q)", ner.LocalRef(name), ner.RemoteRef(name))

	local, lerr := ner.localEndpointSlices.Get(name)
	utilruntime.Must(client.IgnoreNotFound(lerr))
	localExists := !kerrors.IsNotFound(lerr)

	remote, rerr := ner.remoteShadowEndpointSlices.Get(name)
	utilruntime.Must(client.IgnoreNotFound(rerr))
	remoteExists := !kerrors.IsNotFound(rerr)

	// Retrieve the companion indirect ShadowEndpointSlice (present when direct connections are enabled).
	// Only an object carrying the companion label is the companion: the reflection of an unrelated local
	// EndpointSlice may legitimately be named "<name>-indirect", and must never be updated or deleted here.
	indirectName := name + forge.IndirectEndpointSliceSuffix
	remoteIndirect, indirectErr := ner.remoteShadowEndpointSlices.Get(indirectName)
	utilruntime.Must(client.IgnoreNotFound(indirectErr))
	remoteIndirectExists := !kerrors.IsNotFound(indirectErr) &&
		remoteIndirect.GetLabels()[forge.IndirectEndpointSliceLabelKey] == forge.IndirectEndpointSliceLabelValue

	tracer.Step("Retrieved the local and remote objects")

	// Abort the reflection if the remote object is not managed by us, as we do not want to mutate others' objects.
	if remoteExists && (!forge.IsReflected(remote) || !forge.IsEndpointSliceManagedByReflection(remote)) {
		// Prevent misleading warnings triggered by remote non-reflected endpointslices, since they inherit
		// the labels from the service. Hence, vanilla remote endpointslices do also trigger the Handle function.
		if localExists {
			klog.Infof("Skipping reflection of local EndpointSlice %q as remote already exists and is not managed by us", ner.LocalRef(name))
			ner.Event(local, corev1.EventTypeWarning, forge.EventFailedReflection, forge.EventFailedReflectionAlreadyExistsMsg())
		}
		return nil
	}

	// Abort the reflection if the local object has the "skip-reflection" annotation.
	if localExists {
		skipReflection, err := ner.ShouldSkipReflection(local)
		if err != nil {
			klog.Errorf("Failed to check whether local Endpointslice %q should be reflected: %v", ner.LocalRef(name), err)
			return err
		}
		if skipReflection {
			if ner.GetReflectionType() == offloadingv1beta1.DenyList {
				klog.Infof("Skipping reflection of local EndpointSlice %q as marked with the skip annotation", ner.LocalRef(name))
			} else { // AllowList
				klog.Infof("Skipping reflection of local EndpointSlice %q as not marked with the allow annotation", ner.LocalRef(name))
			}
			ner.Event(local, corev1.EventTypeNormal, forge.EventReflectionDisabled, forge.EventObjectReflectionDisabledMsg(ner.GetReflectionType()))
			if !remoteExists { // The shadow object does not already exist, hence no further action is required.
				return nil
			}

			// Otherwise, let pretend the local object does not exist, so that the remote one gets deleted.
			localExists = false
		}
	}

	// Do not reflect non-IPv4 endpointslices (i.e., IPv6 or FQDN), as the Liqo network fabric is IPv4 only and
	// the translation of their addresses would fail forever.
	if localExists && local.AddressType != discoveryv1.AddressTypeIPv4 {
		klog.V(4).Infof("Skipping reflection of local EndpointSlice %q as its address type is %q, while only %q is supported",
			ner.LocalRef(name), local.AddressType, discoveryv1.AddressTypeIPv4)
		if !remoteExists { // The shadow object does not already exist, hence no further action is required.
			return nil
		}

		// Otherwise, let pretend the local object does not exist, so that the remote one gets deleted.
		localExists = false
	}

	tracer.Step("Performed the sanity checks")

	// The local endpointslice does no longer exist. Ensure it is also absent from the remote cluster.
	if !localExists {
		defer tracer.Step("Ensured the absence of the remote object")
		// Forget the cached translations of the slice: a slice re-created later with the same name
		// must observe the current IPAM mappings, and the cache must not grow with every deleted slice.
		ner.translations.Delete(name)
		// Delete the indirect companion first if present.
		if remoteIndirectExists {
			klog.V(4).Infof("Deleting remote indirect shadowendpointslice %q, since local %q does no longer exist",
				ner.RemoteRef(indirectName), ner.LocalRef(name))
			if err := ner.DeleteRemote(ctx, ner.remoteShadowEndpointSlicesClient, "ShadowEndpointSlice", indirectName, remoteIndirect.GetUID()); err != nil {
				return err
			}
		}
		if remoteExists {
			klog.V(4).Infof("Deleting remote shadowendpointslice %q, since local %q does no longer exist", ner.RemoteRef(name), ner.LocalRef(name))
			return ner.DeleteRemote(ctx, ner.remoteShadowEndpointSlicesClient, "ShadowEndpointSlice", name, remote.GetUID())
		}

		klog.V(4).Infof("Local EndpointSlice %q and remote EndpointSlice %q both vanished", ner.LocalRef(name), ner.RemoteRef(name))
		return nil
	}

	shouldProvideDirectConnectionData, err := ner.shouldProvideDirectConnectionData(local)
	if err != nil {
		klog.Errorf("Failed to check direct connection data eligibility for local EndpointSlice %q: %v", ner.LocalRef(name), err)
		return err
	}

	// directIndex holds the addresses listed in the direct-connections data, filled in below before the
	// slice is forged. They travel untranslated in the direct slice, as the provider remaps them through the
	// Configuration of the peer hosting them.
	var directIndex *directconnection.AddressIndex

	// Wrap the address translation logic, so that we do not have to handle errors in the forge logic.
	var terr error
	translator := func(originals []string) []string {
		// Avoid processing further addresses if one already failed.
		if terr != nil {
			return nil
		}

		// Only the direct-connection addresses skip the translation (all the addresses of an endpoint
		// belong to the same pod). Every other address takes the path through this cluster, and is
		// translated exactly as in a slice of a Service without direct connections.
		skip := false
		if len(originals) > 0 {
			_, skip = directIndex.LookupClusterID(originals[0])
		}
		var translations []string
		translations, terr = ner.MapEndpointIPs(name, originals, skip)
		return translations
	}

	// Translator for the indirect companion (used ONLY when direct connections are enabled): never
	// skips translation, so the companion carries the addresses of a plain reflected slice
	// (hub-and-spoke path through the consumer).
	var indirectTerr error
	indirectTranslator := func(originals []string) []string {
		if indirectTerr != nil {
			return nil
		}
		var translations []string
		translations, indirectTerr = ner.MapEndpointIPs(name, originals, false)
		return translations
	}

	var marshaledData, indirectMarshaledData []byte
	// directEndpoints collects the endpoints hosted on OTHER provider clusters (the ones the
	// direct-connections data refers to). The indirect companion is forged from this subset only:
	// endpoints whose address is identical in both slices (e.g. consumer-hosted ones, whose hub
	// representation is the address itself) must appear in the direct slice alone, or the two
	// copies would carry conflicting Ready conditions and the dataplane would resolve the
	// duplicate arbitrarily (silently excluding the endpoint on Cilium).
	var directEndpoints []discoveryv1.Endpoint
	if shouldProvideDirectConnectionData {
		// Gather the data needed to make the providers use the direct connections between them.
		// 1) The address that needs to be remapped.
		// 2) ClusterID of the cluster on which that endpoint is running.

		var remoteConnectionsData directconnection.ClusterAddresses
		// The companion carries the consumer-path form of these very addresses, so its own copy of
		// the data must be keyed by those: the provider attributes each endpoint to a cluster by
		// looking up the addresses the slice it sits in actually contains.
		var indirectConnectionsData directconnection.ClusterAddresses

		// Endpoints skipped below carry no direct-connection data: the translator then handles them as
		// in a slice without direct connections, translating them onto the path through this cluster,
		// and the provider treats them as path-independent. Their readiness thus follows the path
		// they actually take, which no direct link can affect.
		for i := range local.Endpoints {
			endpoint := &local.Endpoints[i]
			if endpoint.NodeName == nil {
				continue
			}
			if endpoint.TargetRef == nil {
				klog.V(4).Infof("Endpoint with IP %q has no targetRef, skipping direct connection data collection for it", endpoint.Addresses)
				continue
			}
			node, err := ner.localNodeClient.Get(*endpoint.NodeName)
			if err != nil {
				if kerrors.IsNotFound(err) {
					klog.V(4).Infof("Node %q not found, skipping direct connection data collection for endpoint %q", *endpoint.NodeName, endpoint.Addresses)
					continue
				}
				klog.Errorf("Failed getting the node %q: %v", *endpoint.NodeName, err)
				return err
			}

			clusterID, err := getters.RetrieveRemoteClusterIDFromNode(node)
			if err != nil {
				klog.Errorf("Failed to retrieve remote cluster ID from node %q: %v", *endpoint.NodeName, err)
				continue
			}

			// No data collection for nodes in the remote cluster or in the central cluster
			if !shouldIncludeDataFromNode(node, clusterID, string(forge.RemoteCluster)) {
				continue
			}

			IPs := endpoint.Addresses
			remoteConnectionsData.Add(clusterID, IPs...)
			// indirectTranslator defers its error to indirectTerr, checked after forging below,
			// so a not-yet-converged IPAM does not block the direct slice from being reflected.
			indirectConnectionsData.Add(clusterID, indirectTranslator(IPs)...)
			directEndpoints = append(directEndpoints, *endpoint)
		}
		if len(remoteConnectionsData.Clusters) == 0 {
			klog.V(4).Infof("Service is set for direct connections but no data found for this endpointslice: %s", local.Name)
		} else {
			var err error

			marshaledData, err = remoteConnectionsData.ToJSON()
			if err != nil {
				klog.Errorf("Failed to marshal direct connection data: %v", err)
				// Reflection is stopped, this error is considered critical to be more detectable
				return err
			}
			indirectMarshaledData, err = indirectConnectionsData.ToJSON()
			if err != nil {
				klog.Errorf("Failed to marshal indirect direct connection data: %v", err)
				return err
			}
			// Both slices of the pair carry the annotations of the local slice plus their own data.
			size := max(len(marshaledData), len(indirectMarshaledData))
			if len(consts.DirectConnectionDataAnnotationKey)+size+totalAnnotationsSize(local) >= maxAnnotationSize {
				err := fmt.Errorf("annotations exceed maximum size of %d bytes (directConnection=%d bytes)", maxAnnotationSize, size)
				klog.Errorf("Failed to reflect local EndpointSlice %q: %v", local.Name, err)
				return err
			}
			klog.V(4).Infof("Direct connection data for endpointslice %q marshaled successfully: %s", local.Name, string(marshaledData))
			directIndex = remoteConnectionsData.BuildIndex()
		}
	}

	target := forge.RemoteShadowEndpointSlice(local, remote, ner.localNodeClient, ner.RemoteNamespace(), translator, ner.ForgingOpts)
	if terr != nil {
		klog.Errorf("Reflection of local EndpointSlice %q to %q failed: %v", ner.LocalRef(name), ner.RemoteRef(name), terr)
		ner.Event(local, corev1.EventTypeWarning, forge.EventFailedReflection, forge.EventFailedReflectionMsg(terr))
		return terr
	}

	if marshaledData != nil {
		target.Annotations[consts.DirectConnectionDataAnnotationKey] = string(marshaledData)
	}
	tracer.Step("Forged the remote shadowendpointslice")

	// Manage the direct ShadowEndpointSlice (create or update).
	if err := ner.ensureRemoteShadowEndpointSlice(ctx, local, target, remote, remoteExists); err != nil {
		return err
	}

	// Manage the indirect ShadowEndpointSlice companion: it exists only when direct connections
	// are enabled AND this slice has endpoints on other provider clusters.
	if shouldProvideDirectConnectionData && len(directEndpoints) > 0 {
		var existingIndirect *offloadingv1beta1.ShadowEndpointSlice
		if remoteIndirectExists {
			existingIndirect = remoteIndirect
		}
		indirectTarget := forge.RemoteIndirectShadowEndpointSlice(local, directEndpoints, existingIndirect,
			ner.localNodeClient, ner.RemoteNamespace(), indirectTranslator, ner.ForgingOpts)
		if indirectTerr != nil {
			klog.Errorf("Indirect translation of local EndpointSlice %q failed: %v", ner.LocalRef(name), indirectTerr)
			ner.Event(local, corev1.EventTypeWarning, forge.EventFailedReflection, forge.EventFailedReflectionMsg(indirectTerr))
			return indirectTerr
		}
		if indirectMarshaledData != nil {
			if indirectTarget.Annotations == nil {
				indirectTarget.Annotations = make(map[string]string)
			}
			indirectTarget.Annotations[consts.DirectConnectionDataAnnotationKey] = string(indirectMarshaledData)
		}

		return ner.ensureRemoteShadowEndpointSlice(ctx, local, indirectTarget, remoteIndirect, remoteIndirectExists)
	} else if remoteIndirectExists {
		// The use-direct-connections annotation was removed from the Service, or the slice no
		// longer has endpoints on other providers: delete the now-stale indirect companion.
		klog.V(4).Infof("Deleting stale indirect shadowendpointslice %q (no direct-connections endpoints to carry)", ner.RemoteRef(indirectName))
		return ner.DeleteRemote(ctx, ner.remoteShadowEndpointSlicesClient, "ShadowEndpointSlice", indirectName, remoteIndirect.GetUID())
	}
	return nil
}

// ShouldUpdateShadowEndpointSlice checks whether it is necessary to update the remote shadowendpointslice, based on the forged one.
func (ner *NamespacedEndpointSliceReflector) ShouldUpdateShadowEndpointSlice(ctx context.Context,
	remote, target *offloadingv1beta1.ShadowEndpointSlice) bool {
	defer trace.FromContext(ctx).Step("Checked whether a shadowendpointslice update was needed")
	return !labels.Equals(remote.GetLabels(), target.GetLabels()) ||
		!labels.Equals(remote.GetAnnotations(), target.GetAnnotations()) ||
		!reflect.DeepEqual(remote.Spec.Template.AddressType, target.Spec.Template.AddressType) ||
		!reflect.DeepEqual(remote.Spec.Template.Endpoints, target.Spec.Template.Endpoints) ||
		!reflect.DeepEqual(remote.Spec.Template.Ports, target.Spec.Template.Ports)
}

// MapEndpointIPFromIPResource maps an IP string using an IP resource.
func (ner *NamespacedEndpointSliceReflector) MapEndpointIPFromIPResource(original string) (string, error) {
	ips, err := ner.localIPs.List(labels.Everything())
	if err != nil {
		return "", fmt.Errorf("failed to list IPs: %w", err)
	}
	for i := range ips {
		if ips[i].Spec.IP.String() == original {
			remappedIP := ipamutils.GetRemappedIP(ips[i])
			if remappedIP == "" {
				return "", fmt.Errorf("resource IP %q (%q) has not been mapped yet", ips[i].Name, ips[i].Spec.IP)
			}
			return remappedIP.String(), nil
		}
	}
	return original, fmt.Errorf("resource IP %s not found", original)
}

// MapEndpointIPs maps the local set of addresses to the corresponding remote ones: addresses within
// the local pod CIDRs are left unchanged, the others are remapped through the IPAM (IP resources).
//
// skipTranslation skips the remapping for ALL the given addresses. It is set, endpoint by endpoint, for
// the direct-connection endpoints of the direct ShadowEndpointSlice of a Service with direct connections
// enabled: those travel untranslated, and are translated by the provider-side ShadowEndpointSlice
// controller through the Configuration of the peer hosting them.
func (ner *NamespacedEndpointSliceReflector) MapEndpointIPs(endpointslice string, originals []string, skipTranslation bool) ([]string, error) {
	if skipTranslation {
		klog.V(4).Infof("Skipping translation of endpoint IPs for EndpointSlice %q, because direct connections are enabled.", ner.LocalRef(endpointslice))
		return originals, nil
	}

	var translations []string
	var err error

	// Retrieve the cache for the given endpointslice. The cache is not synchronized,
	// since we are guaranteed to be the only ones operating on this object.
	ucache, _ := ner.translations.LoadOrStore(endpointslice, map[string]string{})
	cache := ucache.(map[string]string)

	for _, original := range originals {
		// Check if we already know the translation.
		translation, found := cache[original]

		if !found {
			if !ner.isLocalPodIP(original) {
				// Cache miss -> we need to interact with the IPAM to request the translation.
				translation, err = ner.MapEndpointIPFromIPResource(original)
				if err != nil {
					return nil, fmt.Errorf("failed to translate endpoint IP %v: %w", original, err)
				}
			} else {
				// If the IP is in the local podCIDR we don't need to ask  for a translation.
				translation = original
			}
			cache[original] = translation
		}
		translations = append(translations, translation)
		klog.V(6).Infof("Translated local endpoint IP %v to remote %v", original, translation)
	}

	return translations, nil
}

// ShouldSkipReflection returns whether the reflection of the given object should be skipped.
func (ner *NamespacedEndpointSliceReflector) ShouldSkipReflection(obj metav1.Object) (bool, error) {
	// Check if the endpointslice is explicitly marked to be skipped or allowed.
	// If so, we do not care about the reflection policy, as the annotation takes precedence.
	shouldSkip, err := ner.ForcedAllowOrSkip(obj)
	if err != nil {
		return true, err
	} else if shouldSkip != nil {
		return *shouldSkip, nil
	}

	// If no annotation are set, we consider the the standard reflection policy.
	// Note: it is inherited from the service reflector.

	// Check if a service is associated to the EndpointSlice, and whether it is marked to be skipped.
	svcname, ok := obj.GetLabels()[discoveryv1.LabelServiceName]
	if !ok {
		// If the endpointslice is not associated to a service, use standard logic to determine whetever or not
		// to reflect the endpointslice.
		return ner.NamespacedReflector.ShouldSkipReflection(obj)
	}

	svc, err := ner.localServices.Get(svcname)
	// Continue with the standard logic in case the service is not found, as this is likely due to a race conditions
	// (i.e., the service has not yet been cached). If necessary, the informer will trigger a re-enqueue,
	// thus performing once more this check.
	if err != nil {
		return ner.NamespacedReflector.ShouldSkipReflection(obj)
	}

	// The associated service exists, hence check if it is marked to be skipped.
	return ner.NamespacedReflector.ShouldSkipReflection(svc)
}

// ServiceToEndpointSlicesKeyer returns the NamespacedName of all local EndpointSlices associated with the given local Service.
func (ner *NamespacedEndpointSliceReflector) ServiceToEndpointSlicesKeyer(metadata metav1.Object) []types.NamespacedName {
	req, err := labels.NewRequirement(discoveryv1.LabelServiceName, selection.Equals, []string{metadata.GetName()})
	utilruntime.Must(err)
	eps, err := ner.localEndpointSlices.List(labels.NewSelector().Add(*req))
	utilruntime.Must(err)

	keys := make([]types.NamespacedName, 0, len(eps))
	keyer := generic.NamespacedKeyer(ner.LocalNamespace())
	for _, ep := range eps {
		keys = append(keys, keyer(ep)...)
	}

	return keys
}

// shouldProvideDirectConnectionData returns whether the reflector should provide the data to make
// pods deployed on providers communicate through their direct connection.
func (ner *NamespacedEndpointSliceReflector) shouldProvideDirectConnectionData(obj metav1.Object) (bool, error) {
	// Check if a service is associated to the EndpointSlice
	svcname, ok := obj.GetLabels()[discoveryv1.LabelServiceName]
	if !ok {
		return false, nil
	}
	// Retrieve the service from the local cache, done again after ShouldSkipReflection
	svc, err := ner.localServices.Get(svcname)
	if err != nil {
		if kerrors.IsNotFound(err) {
			// Error is not wrapped here to avoid transient errors
			return false, nil
		}
		return false, fmt.Errorf("failed to get service %q for EndpointSlice %q: %w", svcname, obj.GetName(), err)
	}

	// Check if the service is marked to provide direct connection data
	return svc.GetAnnotations()[consts.UseDirectConnectionAnnotationKey] == "true", nil
}

// totalAnnotationsSize computes the total size in bytes of all annotation keys and values in the given object.
func totalAnnotationsSize(obj metav1.Object) int {
	annotations := obj.GetAnnotations()

	size := 0
	for k, v := range annotations {
		size += len(k) + len(v)
	}
	return size
}

// List returns the list of EndpointSlices managed by informers.
func (ner *NamespacedEndpointSliceReflector) List() ([]interface{}, error) {
	listEps, err := ner.localEndpointSlices.List(labels.Everything())
	if err != nil {
		return nil, err
	}
	allSeps, err := ner.remoteShadowEndpointSlices.List(labels.Everything())
	if err != nil {
		return nil, err
	}

	result := make([]interface{}, 0, len(listEps)+len(allSeps))
	for _, eps := range listEps {
		result = append(result, types.NamespacedName{Name: eps.GetName(), Namespace: eps.GetNamespace()})
	}
	for _, sep := range allSeps {
		// Filters indirect shadowendpointslice companions: those are managed as side-effects
		// of their parent EPS reconciliation and must not be enqueued for independent reconciliation.
		if sep.GetLabels()[forge.IndirectEndpointSliceLabelKey] != forge.IndirectEndpointSliceLabelValue {
			result = append(result, types.NamespacedName{Name: sep.GetName(), Namespace: sep.GetNamespace()})
		}
	}
	return result, nil
}

// ensureRemoteShadowEndpointSlice creates the remote ShadowEndpointSlice, or updates it when out of sync
// with the forged one, and records the outcome as an event on the local EndpointSlice. It serves both
// members of a direct/indirect pair, so that they share the same error handling and visibility.
func (ner *NamespacedEndpointSliceReflector) ensureRemoteShadowEndpointSlice(ctx context.Context, local *discoveryv1.EndpointSlice,
	target, remote *offloadingv1beta1.ShadowEndpointSlice, remoteExists bool) error {
	var err error
	var action string
	switch {
	case !remoteExists:
		action = "created"
		_, err = ner.remoteShadowEndpointSlicesClient.Create(ctx, target, metav1.CreateOptions{FieldManager: forge.ReflectionFieldManager})
		if kerrors.IsAlreadyExists(err) {
			klog.Infof("Remote shadowendpointslice %q already exists (local endpointslice: %q)", ner.RemoteRef(target.Name), ner.LocalRef(local.Name))
			return nil
		}
	case ner.ShouldUpdateShadowEndpointSlice(ctx, remote, target):
		action = "updated"
		_, err = ner.remoteShadowEndpointSlicesClient.Update(ctx, target, metav1.UpdateOptions{FieldManager: forge.ReflectionFieldManager})
	default:
		klog.V(4).Infof("Skipping remote shadowendpointslice %q update, as already synced", ner.RemoteRef(target.Name))
		return nil
	}

	if err != nil {
		klog.Errorf("Failed to reflect local EndpointSlice %q to remote shadowendpointslice %q: %v",
			ner.LocalRef(local.Name), ner.RemoteRef(target.Name), err)
		if !kerrors.IsConflict(err) {
			ner.Event(local, corev1.EventTypeWarning, forge.EventFailedReflection, forge.EventFailedReflectionMsg(err))
		}
		return err
	}

	klog.Infof("Remote shadowendpointslice %q successfully %s (local endpointslice: %q)", ner.RemoteRef(target.Name), action, ner.LocalRef(local.Name))
	ner.Event(local, corev1.EventTypeNormal, forge.EventSuccessfulReflection, forge.EventSuccessfulReflectionMsg())
	trace.FromContext(ctx).Step(fmt.Sprintf("The remote shadowendpointslice %q was %s", target.Name, action))
	return nil
}

func (ner *NamespacedEndpointSliceReflector) isLocalPodIP(ip string) bool {
	for i := range ner.localPodCIDRs {
		if ner.localPodCIDRs[i].Contains(net.ParseIP(ip)) {
			return true
		}
	}

	return false
}

// shouldIncludeDataFromNode returns whether to include the direct connection data (IP and clusterID)
// of the pods deployed on this node. Only pods on virtual nodes of clusters OTHER than the one this
// VK reflects to are included.
func shouldIncludeDataFromNode(node *corev1.Node, nodeClusterID, remoteClusterID string) bool {
	if node == nil {
		return false
	}

	if node.Labels == nil {
		return false
	}

	if !utils.IsVirtualNode(node) {
		return false
	}

	if nodeClusterID == remoteClusterID {
		return false
	}

	return true
}
