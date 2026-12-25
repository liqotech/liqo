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

package nsoffctrl

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	k8shelper "k8s.io/component-helpers/scheduling/corev1"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	offloadingv1beta1 "github.com/liqotech/liqo/apis/offloading/v1beta1"
	"github.com/liqotech/liqo/internal/crdReplicator/reflection"
	liqoconst "github.com/liqotech/liqo/pkg/consts"
	"github.com/liqotech/liqo/pkg/utils/getters"
	virtualnodeutils "github.com/liqotech/liqo/pkg/utils/virtualnode"
)

func (r *NamespaceOffloadingReconciler) enforceClusterSelector(ctx context.Context,
	nsoff *offloadingv1beta1.NamespaceOffloading,
	clusterIDToNsMap map[string]*offloadingv1beta1.NamespaceMap) error {
	virtualNodes, err := getters.ListVirtualNodesByLabels(ctx, r.Client, labels.Everything())
	if err != nil {
		return fmt.Errorf("failed to retrieve VirtualNodes: %w", err)
	}
	clusterIDs := getters.RetrieveClusterIDsFromVirtualNodes(virtualNodes)

	// Check if there is a NamespaceMap for each remote cluster ID
	for _, clusterID := range clusterIDs {
		if _, exists := clusterIDToNsMap[clusterID]; !exists {
			return fmt.Errorf("no NamespaceMap found for remote cluster ID: %s", clusterID)
		}
	}

	var errs []error
	for i := range virtualNodes.Items {
		match, err := MatchVirtualNodeSelectorTerms(ctx, r.Client, &virtualNodes.Items[i], &nsoff.Spec.ClusterSelector)
		if err != nil {
			r.Recorder.Eventf(nsoff, corev1.EventTypeWarning, "Invalid", "Invalid ClusterSelector: %v", err)
			// We end the processing here, as this error will be triggered for all the virtual nodes.
			return fmt.Errorf("invalid ClusterSelector: %w", err)
		}

		nm := clusterIDToNsMap[string(virtualNodes.Items[i].Spec.ClusterID)]

		if match {
			if err = addDesiredMapping(ctx, r.Client, nsoff.Namespace, r.remoteNamespaceName(nsoff),
				nsoff.Spec.RemoteNamespaceMetadata, nm); err != nil {
				errs = append(errs, fmt.Errorf("adding namespace %q to NamespaceMap %s: %w", nsoff.Namespace, nm.Name, err))
			}
		} else {
			// Ensure old mappings are removed in case the cluster selector is updated.
			if err = removeDesiredMapping(ctx, r.Client, nsoff.Namespace, nm); err != nil {
				errs = append(errs, fmt.Errorf("removing namespace %q from NamespaceMap %s: %w", nsoff.Namespace, nm.Name, err))
			}
		}
	}

	return errors.Join(errs...)
}

func (r *NamespaceOffloadingReconciler) getClusterIDMap(ctx context.Context) (map[string]*offloadingv1beta1.NamespaceMap, error) {
	// Build the selector to consider only local NamespaceMaps.
	metals := reflection.LocalResourcesLabelSelector()
	selector, err := metav1.LabelSelectorAsSelector(&metals)
	utilruntime.Must(err)

	nms := &offloadingv1beta1.NamespaceMapList{}
	if err := r.List(ctx, nms, client.MatchingLabelsSelector{Selector: selector}); err != nil {
		return nil, fmt.Errorf("failed to retrieve NamespaceMaps: %w", err)
	}

	clusterIDMap := make(map[string]*offloadingv1beta1.NamespaceMap)
	for i := range nms.Items {
		nm := &nms.Items[i]
		if v := nm.Labels[liqoconst.RemoteClusterID]; v != "" {
			clusterIDMap[v] = nm
		}
	}

	if len(clusterIDMap) == 0 {
		klog.Info("No NamespaceMaps are present at the moment in the cluster")
	}

	return clusterIDMap, nil
}

// MatchVirtualNodeSelectorTerms checks if the node match the node selector.
func MatchVirtualNodeSelectorTerms(ctx context.Context, cl client.Client, virtualNode *offloadingv1beta1.VirtualNode,
	selector *corev1.NodeSelector) (bool, error) {
	// Shortcircuit the matching logic, to always return a positive outcome in case no selector is specified.
	if len(selector.NodeSelectorTerms) == 0 {
		return true, nil
	}
	var n *corev1.Node
	n, err := virtualnodeutils.ForgeFakeNodeFromVirtualNode(ctx, cl, virtualNode)
	if err != nil {
		return false, fmt.Errorf("failed to forge fake node from VirtualNode: %w", err)
	}
	return k8shelper.MatchNodeSelectorTerms(n, selector)
}
