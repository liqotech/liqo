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

package provider

import (
	"testing"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	offloadingv1beta1 "github.com/liqotech/liqo/apis/offloading/v1beta1"
)

func TestCustomResourceRegistration(t *testing.T) {
	for _, tt := range []struct {
		name        string
		optional    bool
		statusSync  bool
		unavailable bool
		wantProbe   bool
		wantReflect bool
		wantErr     bool
	}{
		{name: "required missing CRD is skipped", wantProbe: true},
		{name: "required discovery error is fatal", unavailable: true, wantProbe: true, wantErr: true},
		{name: "optional spec does not depend on discovery", optional: true, unavailable: true, wantReflect: true},
		{name: "optional status probe cannot block spec", optional: true, statusSync: true, unavailable: true, wantProbe: true, wantReflect: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewClientset()
			if tt.unavailable {
				client.PrependReactor("get", "resource", func(clienttesting.Action) (bool, runtime.Object, error) {
					return true, nil, kerrors.NewServiceUnavailable("discovery unavailable")
				})
			}
			cfg := &offloadingv1beta1.CustomResourceReflectorConfig{
				Group: "example.io", Version: "v1", Resource: "widgets", Optional: tt.optional, StatusSync: tt.statusSync,
				ReflectorConfig: offloadingv1beta1.ReflectorConfig{NumWorkers: 1},
			}
			r, err := customResourceReflector(client, cfg)
			if (err != nil) != tt.wantErr || (r != nil) != tt.wantReflect {
				t.Fatalf("reflector registered: %t, err: %v", r != nil, err)
			}
			if probed := len(client.Actions()) != 0; probed != tt.wantProbe {
				t.Errorf("discovery probed: %t, want %t", probed, tt.wantProbe)
			}
		})
	}
}
