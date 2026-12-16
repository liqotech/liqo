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

package uninstaller

import (
	"context"
	"fmt"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
)

// WaitForResources waits until existing peerings are disabled and associated resources are removed.
func WaitForResources(ctx context.Context, client dynamic.Interface, phase phase) error {
	klog.Info("Waiting for Liqo Resources to be correctly deleted")
	var wg sync.WaitGroup
	deletionResult := make(chan *resultType, len(toCheck))
	conditionResult := make(chan *resultType, ConditionsToCheck)
	for i := range toCheck {
		if toCheck[i].phase == phase {
			wg.Add(1)
			go WaitForEffectiveDeletion(ctx, client, &toCheck[i], deletionResult, &wg, CheckDeletion)
		}
	}
	if phase == PhaseUnpeering {
		wg.Add(1)
		go WaitForEffectiveDeletion(ctx, client, &toCheckDeleted{}, conditionResult, &wg, CheckUnjoin)
	}
	wg.Wait()

	close(deletionResult)
	close(conditionResult)

	for elem := range deletionResult {
		if !elem.Success {
			klog.Errorf("Error while waiting for %s to be deleted", elem.Resource.gvr.GroupResource())
			return fmt.Errorf("error while waiting for %s to be deleted", elem.Resource.gvr.GroupResource())
		}
		printLabels, _ := generateLabelString(elem.Resource.labelSelector)
		klog.Infof("%s instances with %q labels correctly deleted", elem.Resource.gvr.GroupResource(), printLabels)
	}
	for elem := range conditionResult {
		if !elem.Success {
			klog.Errorf("Failed to complete the unpeering process")
			return fmt.Errorf("failed to complete the unpeering process")
		}
		klog.Info("All peerings have been correctly teared down")
	}

	return nil
}

// WaitForEffectiveDeletion waits until toCheck resources are deleted.
func WaitForEffectiveDeletion(ctx context.Context, client dynamic.Interface, toCheck *toCheckDeleted, result chan *resultType, wg *sync.WaitGroup,
	funcCheck func(context.Context, dynamic.Interface, *resultType, chan struct{}, *toCheckDeleted)) {
	defer wg.Done()
	ticker := time.NewTicker(TickerInterval)
	timeout := time.NewTicker(TickerTimeout)
	quit := make(chan struct{})
	var res = &resultType{
		Resource: ptr.Deref(toCheck, toCheckDeleted{}),
		Success:  false,
	}
	for {
		select {
		case <-ctx.Done():
			ticker.Stop()
			timeout.Stop()
			result <- res
			return
		case <-timeout.C:
			closeQuit(quit)
		case <-ticker.C:
			funcCheck(ctx, client, res, quit, toCheck)
		case <-quit:
			ticker.Stop()
			timeout.Stop()
			result <- res
			return
		}
	}
}

// CheckDeletion checks if the resources of a certain type have been deleted.
func CheckDeletion(ctx context.Context, client dynamic.Interface, res *resultType, quit chan struct{}, toCheck *toCheckDeleted) {
	value, wError := CheckObjectsDeletion(ctx, client, toCheck)
	if !value && wError == nil && toCheck.cleanup != nil {
		if err := toCheck.cleanup(ctx, client); err != nil {
			klog.Infof("Error while retrying deletion of resource %s: %s", toCheck.gvr.GroupResource(), err.Error())
		}
		value, wError = CheckObjectsDeletion(ctx, client, toCheck)
	}
	if value {
		res.Success = true
		closeQuit(quit)
	}
	if wError != nil {
		klog.Infof("Error while waiting for deletion of resource %s: %s", toCheck.gvr.GroupResource(), wError.Error())
		closeQuit(quit)
	}
	printLabels, _ := generateLabelString(toCheck.labelSelector)
	klog.Infof("Waiting for %s instances with %s labels to be correctly deleted", toCheck.gvr.GroupResource(), printLabels)
}

// CheckUnjoin checks if all peering are disabled.
func CheckUnjoin(ctx context.Context, client dynamic.Interface, res *resultType, quit chan struct{}, _ *toCheckDeleted) {
	foreignClusterList, err := getForeignList(ctx, client)
	if err != nil {
		closeQuit(quit)
		return
	}

	flag := checkPeeringsStatus(foreignClusterList)
	if flag {
		klog.Infof("All peering are disabled")
		res.Success = true
		closeQuit(quit)
	}
}

// CheckObjectsDeletion verifies that objects of a certain type have been deleted or are not present on the server.
// It returns true when this last condition is verified.
func CheckObjectsDeletion(ctx context.Context, client dynamic.Interface, objectsToCheck *toCheckDeleted) (bool, error) {
	if objectsToCheck == nil {
		return true, nil
	}

	var (
		objectList  *unstructured.UnstructuredList
		err         error
		labelString string
	)

	if labelString, err = generateLabelString(objectsToCheck.labelSelector); err != nil {
		return false, err
	}
	options := metav1.ListOptions{
		LabelSelector: labelString,
	}

	objectList, err = client.Resource(objectsToCheck.gvr).Namespace("").List(ctx, options)

	if apierrors.IsNotFound(err) {
		return true, nil
	}

	if err != nil {
		return false, err
	}

	if len(objectList.Items) == 0 {
		klog.V(6).Infof("%s not found", objectsToCheck.gvr)
		return true, nil
	}

	return false, nil
}

func closeQuit(quit chan struct{}) {
	select {
	case <-quit:
	default:
		close(quit)
	}
}
