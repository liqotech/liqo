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

package v1beta1

// AwsConfig contains the AWS configuration and access key for the Liqo user and the current EKS cluster.
type AwsConfig struct {
	// AwsUserArn is the ARN of the IAM user the access key belongs to. Empty when AwsRoleArn is set.
	AwsUserArn string `json:"awsUserArn,omitempty"`
	// AwsAccessKeyID is the ID of the access key of the IAM user. Empty when AwsRoleArn is set.
	AwsAccessKeyID string `json:"awsAccessKeyID,omitempty"`
	// AwsSecretAccessKey is the secret of the access key of the IAM user. Empty when AwsRoleArn is set.
	AwsSecretAccessKey string `json:"awsSecretAccessKey,omitempty"`
	// AwsRoleArn is the ARN of the IAM role to assume to access the cluster, in place of using an access key.
	AwsRoleArn string `json:"awsRoleArn,omitempty"`

	AwsRegion      string `json:"awsRegion"`
	AwsClusterName string `json:"awsClusterName"`
}
