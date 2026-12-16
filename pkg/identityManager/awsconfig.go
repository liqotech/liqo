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

package identitymanager

import (
	"errors"

	"github.com/liqotech/liqo/pkg/utils/args"
)

// LocalAwsConfig contains the AWS configuration and access key for the Liqo user and the current EKS cluster.
type LocalAwsConfig struct {
	AwsAccessKeyID     string
	AwsSecretAccessKey string
	AwsRegion          string
	AwsClusterName     string

	// UseIAMRoles makes Liqo issue IAM roles to assume, rather than IAM users with an access key.
	UseIAMRoles bool
	// TrustedPrincipals maps each consumer cluster ID to the ARN of the IAM principal allowed to assume its roles.
	TrustedPrincipals args.StringMap

	// these ones are filled at runtime in the init function
	AwsClusterEndpoint string
	AwsClusterCA       []byte
}

// IsEmpty indicates that some of the required values is not set.
func (ac *LocalAwsConfig) IsEmpty() bool {
	if ac == nil || ac.AwsRegion == "" || ac.AwsClusterName == "" {
		return true
	}
	return !ac.UseIAMRoles && !ac.hasAccessKey()
}

// Validate checks that the configuration is consistent.
func (ac *LocalAwsConfig) Validate() error {
	if ac == nil || !ac.UseIAMRoles {
		return nil
	}
	if ac.AwsRegion == "" || ac.AwsClusterName == "" {
		return errors.New("the AWS region and the EKS cluster name are required to use IAM roles")
	}
	if (ac.AwsAccessKeyID == "") != (ac.AwsSecretAccessKey == "") {
		return errors.New("the AWS access key ID and the secret access key must be either both set or both empty")
	}
	return nil
}

func (ac *LocalAwsConfig) hasAccessKey() bool {
	return ac.AwsAccessKeyID != "" && ac.AwsSecretAccessKey != ""
}
