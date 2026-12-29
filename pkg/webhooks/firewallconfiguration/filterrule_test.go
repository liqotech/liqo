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

package firewallconfiguration

import (
	"testing"

	"github.com/stretchr/testify/assert"

	firewallapi "github.com/liqotech/liqo/apis/networking/v1beta1/firewall"
)

func TestCheckFilterRuleTCPMssClamp(t *testing.T) {
	tcp := firewallapi.Match{
		Op:    firewallapi.MatchOperationEq,
		Proto: &firewallapi.MatchProto{Value: firewallapi.L4ProtoTCP},
	}
	ip := firewallapi.Match{
		Op: firewallapi.MatchOperationEq,
		IP: &firewallapi.MatchIP{Position: firewallapi.MatchPositionDst, Value: "192.0.2.0/24"},
	}

	tests := []struct {
		name    string
		matches []firewallapi.Match
		wantErr bool
	}{
		{name: "TCP only", matches: []firewallapi.Match{tcp}},
		{name: "TCP before IP", matches: []firewallapi.Match{tcp, ip}},
		{name: "IP before TCP", matches: []firewallapi.Match{ip, tcp}},
		{name: "IP without TCP", matches: []firewallapi.Match{ip}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkFilterRule(&firewallapi.FilterRule{
				Action: firewallapi.ActionTCPMssClamp,
				Match:  tt.matches,
			})
			if tt.wantErr {
				assert.EqualError(t, err, "tcp mss clamp rule should have a match for tcp protocol")
			} else {
				assert.NoError(t, err)
			}
		})
	}
}
