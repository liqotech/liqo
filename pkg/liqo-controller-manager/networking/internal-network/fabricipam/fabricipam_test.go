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

package fabricipam

import (
	"testing"
)

func TestIPAMReleaseAllowsReuse(t *testing.T) {
	// /30 has 4 addresses (.0, .1, .2, .3); newIPAM reserves .0 and .1 (lastAllocatedIP starts at .2).
	ipam, err := newIPAM("10.80.0.0/30")
	if err != nil {
		t.Fatalf("newIPAM failed: %v", err)
	}

	ipA, err := ipam.Allocate("node-a")
	if err != nil {
		t.Fatalf("allocate node-a failed: %v", err)
	}
	wantIP := ipA.String()
	if _, err := ipam.Allocate("node-b"); err != nil {
		t.Fatalf("allocate node-b failed: %v", err)
	}
	if _, err := ipam.Allocate("node-c"); err == nil {
		t.Fatalf("expected pool exhaustion before release")
	}

	ipam.Release("node-a")
	ipam.Release("unknown-node") // safe no-op

	reused, err := ipam.Allocate("node-c")
	if err != nil {
		t.Fatalf("allocate node-c after release failed: %v", err)
	}
	if reused.String() != wantIP {
		t.Fatalf("expected released IP %s, got %s", wantIP, reused.String())
	}
}
