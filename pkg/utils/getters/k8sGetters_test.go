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

package getters_test

import (
	"context"
	"testing"

	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/liqotech/liqo/pkg/consts"
	"github.com/liqotech/liqo/pkg/utils/getters"
)

func controllerManagerDeployment(name string, annotations map[string]string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "liqo",
			Labels: map[string]string{
				consts.K8sAppNameKey:      "controller-manager",
				consts.K8sAppComponentKey: "controller-manager",
			},
			Annotations: annotations,
		},
	}
}

func TestIsControllerManagerUninstalling(t *testing.T) {
	testCases := []struct {
		name        string
		objects     []client.Object
		expected    bool
		expectError bool
	}{
		{
			name:     "deployment without annotation",
			objects:  []client.Object{controllerManagerDeployment("liqo-controller-manager", nil)},
			expected: false,
		},
		{
			name: "deployment marked as uninstalling",
			objects: []client.Object{controllerManagerDeployment("liqo-controller-manager", map[string]string{
				consts.UninstallingAnnotationKey: consts.UninstallingAnnotationValue,
			})},
			expected: true,
		},
		{
			name:        "deployment not found",
			objects:     nil,
			expectError: true,
		},
		{
			name: "multiple controller manager deployments",
			objects: []client.Object{
				controllerManagerDeployment("liqo-controller-manager", nil),
				controllerManagerDeployment("other-controller-manager", nil),
			},
			expectError: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			scheme := runtime.NewScheme()
			g.Expect(appsv1.AddToScheme(scheme)).To(Succeed())

			cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.objects...).Build()

			uninstalling, err := getters.IsControllerManagerUninstalling(context.Background(), cl, "liqo")
			if tc.expectError {
				g.Expect(err).To(HaveOccurred())
				return
			}
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(uninstalling).To(Equal(tc.expected))
		})
	}
}
