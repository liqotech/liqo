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
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/awserr"
	"github.com/aws/aws-sdk-go/service/eks"
	"github.com/aws/aws-sdk-go/service/iam"

	responsetypes "github.com/liqotech/liqo/pkg/identityManager/responseTypes"
)

type trustPolicy struct {
	Version   string
	Statement []trustStatement
}

type trustStatement struct {
	Effect    string
	Principal map[string]string
	Action    []string
}

// approveWithRole issues an IAM role that the principal of the consumer cluster can assume,
// and maps it to the given Kubernetes user and group through an EKS access entry.
func (identityProvider *iamIdentityProvider) approveWithRole(ctx context.Context, options *SigningRequestOptions,
	roleName, username, group string, tags map[string]string) (*responsetypes.SigningRequestResponse, error) {
	principal := identityProvider.localAwsConfig.TrustedPrincipals.StringMap[string(options.Cluster)]
	if principal == "" {
		return nil, fmt.Errorf("no trusted AWS principal configured for cluster %q", options.Cluster)
	}

	roleArn, err := identityProvider.ensureIamRole(ctx, roleName, principal, tags)
	if err != nil {
		return nil, fmt.Errorf("unable to ensure IAM role %q: %w", roleName, err)
	}

	if err := identityProvider.ensureAccessEntry(ctx, roleArn, username, group); err != nil {
		return nil, fmt.Errorf("unable to ensure the EKS access entry for role %q: %w", roleArn, err)
	}

	if err := identityProvider.storeRemoteIdentity(ctx, options, map[string][]byte{
		AwsIAMRoleArnSecretKey:       []byte(roleArn),
		awsTrustedPrincipalSecretKey: []byte(principal),
	}); err != nil {
		return nil, fmt.Errorf("unable to store the identity for role %q: %w", roleArn, err)
	}

	return identityProvider.forgeResponse(&responsetypes.AwsIdentityResponse{IamRoleArn: roleArn}), nil
}

func (identityProvider *iamIdentityProvider) ensureIamRole(ctx context.Context,
	name, principal string, tags map[string]string) (string, error) {
	policy, err := json.Marshal(trustPolicy{
		Version: "2012-10-17",
		Statement: []trustStatement{{
			Effect:    "Allow",
			Principal: map[string]string{"AWS": principal},
			// EKS Pod Identity sessions carry transitive tags, hence assuming the role requires also sts:TagSession.
			Action: []string{"sts:AssumeRole", "sts:TagSession"},
		}},
	})
	if err != nil {
		return "", err
	}

	created, err := identityProvider.iamSvc.CreateRoleWithContext(ctx, &iam.CreateRoleInput{
		RoleName:                 aws.String(name),
		Description:              aws.String("Role assumed by a Liqo consumer cluster to access this EKS cluster"),
		AssumeRolePolicyDocument: aws.String(string(policy)),
		Tags:                     forgeIamTags(tags),
	})
	if err == nil {
		return aws.StringValue(created.Role.Arn), nil
	}
	if !isAwsError(err, iam.ErrCodeEntityAlreadyExistsException) {
		return "", err
	}

	existing, err := identityProvider.iamSvc.GetRoleWithContext(ctx, &iam.GetRoleInput{RoleName: aws.String(name)})
	if err != nil {
		return "", err
	}
	if !isManagedByLiqo(existing.Role) {
		return "", errors.New("the role already exists and is not managed by Liqo")
	}

	// The trusted principal may have changed since the role was created.
	if _, err := identityProvider.iamSvc.UpdateAssumeRolePolicyWithContext(ctx, &iam.UpdateAssumeRolePolicyInput{
		RoleName:       aws.String(name),
		PolicyDocument: aws.String(string(policy)),
	}); err != nil {
		return "", err
	}

	return aws.StringValue(existing.Role.Arn), nil
}

func (identityProvider *iamIdentityProvider) ensureAccessEntry(ctx context.Context, roleArn, username, group string) error {
	clusterName := aws.String(identityProvider.localAwsConfig.AwsClusterName)
	groups := aws.StringSlice([]string{group})

	_, err := identityProvider.eksSvc.CreateAccessEntryWithContext(ctx, &eks.CreateAccessEntryInput{
		ClusterName:      clusterName,
		PrincipalArn:     aws.String(roleArn),
		Username:         aws.String(username),
		KubernetesGroups: groups,
	})
	if !isAwsError(err, eks.ErrCodeResourceInUseException) {
		return err
	}

	_, err = identityProvider.eksSvc.UpdateAccessEntryWithContext(ctx, &eks.UpdateAccessEntryInput{
		ClusterName:      clusterName,
		PrincipalArn:     aws.String(roleArn),
		Username:         aws.String(username),
		KubernetesGroups: groups,
	})
	return err
}

func isManagedByLiqo(role *iam.Role) bool {
	for _, tag := range role.Tags {
		if aws.StringValue(tag.Key) == managedByTagKey {
			return aws.StringValue(tag.Value) == managedByTagValue
		}
	}
	return false
}

func isAwsError(err error, code string) bool {
	var aerr awserr.Error
	return errors.As(err, &aerr) && aerr.Code() == code
}
