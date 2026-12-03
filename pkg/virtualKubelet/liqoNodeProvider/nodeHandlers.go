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

package liqonodeprovider

import (
	"context"
	"fmt"
	"maps"
	"os"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
)

// HandleNodeStatusUpdateError heals the node object after a failed status update: it creates the node when it is
// missing (together with the CSINode object it owns), otherwise it retries the status update.
// It is meant to be used as the error handler of the virtual kubelet node controller.
func (p *LiqoNodeProvider) HandleNodeStatusUpdateError(ctx context.Context, _ error) error {
	klog.Info("node setting up")
	newNode := p.GetNode().DeepCopy()

	klog.Infof("Restart check")
	if newNode == nil || newNode.GetName() == "" {
		klog.Errorf("Restarting the pod")
		if newNode == nil {
			klog.Errorf("newNode is nil")
		} else if newNode.GetName() == "" {
			klog.Errorf("newNode.Name is empty")
		}
		klog.Flush() // Force flush before exit
		os.Exit(1)
	}

	if p.IsTerminating() {
		// This avoids the re-creation of terminated nodes.
		klog.Info("skipping: node is in terminating phase")
		return nil
	}

	klog.Infof("attempting to get node: %s", newNode.GetName())

	oldNode, err := p.localClient.CoreV1().Nodes().Get(ctx, newNode.GetName(), metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		klog.Info("node not found, creating new node")
		if err := p.createNode(ctx, newNode); err != nil {
			return fmt.Errorf("enforcing the Node: %w", err)
		}
		return nil
	case err != nil:
		klog.Error(err, "node error")
		return err
	}

	klog.Info("node exists, updating status")
	oldNode.Status = newNode.Status
	if _, err = p.localClient.CoreV1().Nodes().UpdateStatus(ctx, oldNode, metav1.UpdateOptions{}); err != nil {
		klog.Errorf("updating the status of node %q: %v", oldNode.GetName(), err)
		return err
	}

	klog.Infof("Status of node %q correctly updated", oldNode.GetName())
	return nil
}

func (p *LiqoNodeProvider) createNode(ctx context.Context, node *corev1.Node) error {
	created, err := p.localClient.CoreV1().Nodes().Create(ctx, stripInheritedFields(node), metav1.CreateOptions{})
	if err != nil {
		klog.Errorf("Failed to create node %q: %v", node.GetName(), err)
		return err
	}
	klog.Infof("Node %q correctly created", created.GetName())

	// The node may have just been created with a new UID: make sure it owns a CSINode object as well.
	if err := p.EnsureCSINode(ctx); err != nil {
		return fmt.Errorf("setting up the CSINode object for node %q: %w", created.GetName(), err)
	}

	return nil
}

// stripInheritedFields returns a copy of the given node without the fields inherited from the previous incarnation
// of the object (UID, resource version, finalizers, deletion timestamp...). Only what describes the node itself
// (name, labels, annotations, spec, status) is preserved, so that re-creating a node whose object has been deleted
// does not resurrect a lifecycle owned by the API server or by other actors (e.g. a finalizer added by an external
// controller, that would stick to the re-created node and that nobody would remove anymore).
func stripInheritedFields(node *corev1.Node) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:        node.GetName(),
			Namespace:   node.GetNamespace(),
			Labels:      maps.Clone(node.GetLabels()),
			Annotations: maps.Clone(node.GetAnnotations()),
		},
		Spec:   *node.Spec.DeepCopy(),
		Status: *node.Status.DeepCopy(),
	}
}
