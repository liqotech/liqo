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
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"maps"
	"regexp"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/awserr"
	"github.com/aws/aws-sdk-go/aws/credentials"
	"github.com/aws/aws-sdk-go/aws/session"
	"github.com/aws/aws-sdk-go/service/eks"
	"github.com/aws/aws-sdk-go/service/eks/eksiface"
	"github.com/aws/aws-sdk-go/service/iam"
	"github.com/aws/aws-sdk-go/service/iam/iamiface"
	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1beta1 "github.com/liqotech/liqo/apis/authentication/v1beta1"
	"github.com/liqotech/liqo/pkg/consts"
	responsetypes "github.com/liqotech/liqo/pkg/identityManager/responseTypes"
	"github.com/liqotech/liqo/pkg/liqo-controller-manager/authentication"
	"github.com/liqotech/liqo/pkg/utils/resource"
)

const (
	namespaceKubeSystem      = "kube-system"
	awsAuthConfigMapName     = "aws-auth"
	awsAuthConfigMapUsersKey = "mapUsers"
)

type iamIdentityProvider struct {
	localAwsConfig *LocalAwsConfig
	cl             client.Client
	localClusterID string

	iamSvc iamiface.IAMAPI
	eksSvc eksiface.EKSAPI
}

type mapUser struct {
	UserArn  string   `json:"userarn"`
	Username string   `json:"username"`
	Groups   []string `json:"groups"`
}

func (identityProvider *iamIdentityProvider) init(ctx context.Context) error {
	awsConfig := &aws.Config{Region: aws.String(identityProvider.localAwsConfig.AwsRegion)}
	if identityProvider.localAwsConfig.hasAccessKey() {
		awsConfig.Credentials = credentials.NewStaticCredentialsFromCreds(credentials.Value{
			AccessKeyID:     identityProvider.localAwsConfig.AwsAccessKeyID,
			SecretAccessKey: identityProvider.localAwsConfig.AwsSecretAccessKey,
		})
	}

	// Without an access key, the session relies on the credentials of the pod (IRSA or EKS Pod Identity).
	sess, err := session.NewSession(awsConfig)
	if err != nil {
		klog.Error(err)
		return err
	}
	identityProvider.iamSvc = iam.New(sess)
	identityProvider.eksSvc = eks.New(sess)

	eksCluster, err := identityProvider.getEksClusterInfo(ctx)
	if err != nil {
		klog.Error(err)
		return err
	}

	identityProvider.localAwsConfig.AwsClusterEndpoint = *eksCluster.Endpoint
	identityProvider.localAwsConfig.AwsClusterCA = []byte(*eksCluster.CertificateAuthority.Data)

	return nil
}

func (identityProvider *iamIdentityProvider) GetRemoteCertificate(ctx context.Context,
	options *SigningRequestOptions) (response *responsetypes.SigningRequestResponse, err error) {
	response = &responsetypes.SigningRequestResponse{
		ResponseType: responsetypes.SigningRequestResponseIAM,
	}
	secretName := remoteCertificateSecretName(options)
	var secret corev1.Secret
	if err := identityProvider.cl.Get(ctx, types.NamespacedName{
		Namespace: options.TenantNamespace,
		Name:      secretName,
	}, &secret); err != nil {
		if kerrors.IsNotFound(err) {
			klog.V(4).Info(err)
		} else {
			klog.Error(err)
		}
		return response, err
	}

	if !identityProvider.isUpToDate(&secret, options) {
		klog.Infof("The AWS identity stored in secret %q does not match the configuration, issuing a new one", client.ObjectKeyFromObject(&secret))
		return response, kerrors.NewNotFound(corev1.Resource("secrets"), secretName)
	}

	return identityProvider.forgeResponse(&responsetypes.AwsIdentityResponse{
		IamUserArn:      string(secret.Data[AwsIAMUserArnSecretKey]),
		IamRoleArn:      string(secret.Data[AwsIAMRoleArnSecretKey]),
		AccessKeyID:     string(secret.Data[AwsAccessKeyIDSecretKey]),
		SecretAccessKey: string(secret.Data[AwsSecretAccessKeySecretKey]),
	}), nil
}

// isUpToDate checks whether the stored identity is of the configured kind and, for roles, trusts the configured principal.
func (identityProvider *iamIdentityProvider) isUpToDate(secret *corev1.Secret, options *SigningRequestOptions) bool {
	if !identityProvider.localAwsConfig.UseIAMRoles {
		return len(secret.Data[AwsAccessKeyIDSecretKey]) > 0
	}
	principal := identityProvider.localAwsConfig.TrustedPrincipals.StringMap[string(options.Cluster)]
	return len(secret.Data[AwsIAMRoleArnSecretKey]) > 0 && string(secret.Data[awsTrustedPrincipalSecretKey]) == principal
}

// forgeResponse completes the identity with the information about the local cluster.
func (identityProvider *iamIdentityProvider) forgeResponse(identity *responsetypes.AwsIdentityResponse) *responsetypes.SigningRequestResponse {
	identity.EksClusterName = identityProvider.localAwsConfig.AwsClusterName
	identity.EksClusterEndpoint = identityProvider.localAwsConfig.AwsClusterEndpoint
	identity.EksClusterCertificateAuthorityData = identityProvider.localAwsConfig.AwsClusterCA
	identity.Region = identityProvider.localAwsConfig.AwsRegion

	return &responsetypes.SigningRequestResponse{
		ResponseType:        responsetypes.SigningRequestResponseIAM,
		AwsIdentityResponse: *identity,
	}
}

var nonAlphanumericRegex = regexp.MustCompile(`[^a-zA-Z0-9 ]+`)

func clearString(str string) string {
	return nonAlphanumericRegex.ReplaceAllString(str, "")
}

func (identityProvider *iamIdentityProvider) ApproveSigningRequest(ctx context.Context,
	options *SigningRequestOptions) (response *responsetypes.SigningRequestResponse, err error) {
	var username string
	var organization string

	switch options.IdentityType {
	case authv1beta1.ControlPlaneIdentityType:
		username = authentication.CommonNameControlPlaneCSR(options.Cluster)
		organization = authentication.OrganizationControlPlaneCSR()
	case authv1beta1.ResourceSliceIdentityType:
		if options.ResourceSlice == nil {
			klog.Error("resource slice is nil")
			return response, fmt.Errorf("resource slice is nil")
		}

		username = authentication.CommonNameResourceSliceCSR(options.ResourceSlice)
		organization = authentication.OrganizationResourceSliceCSR(options.ResourceSlice)
	default:
		klog.Errorf("identity type %v not supported", options.IdentityType)
		return response, fmt.Errorf("identity type %v not supported", options.IdentityType)
	}

	// the IAM user and role names have to have <= 64 characters
	s := fmt.Sprintf("%s-%s-%s", username, organization, identityProvider.localClusterID)
	h := sha256.New()
	_, _ = h.Write([]byte(s))
	bs := h.Sum(nil)
	bsStr := clearString(base64.StdEncoding.EncodeToString(bs))
	iamName := fmt.Sprintf("liqo-%s", bsStr)
	if len(iamName) > 63 {
		iamName = iamName[:63]
	}
	klog.Infof("IAM identity name: %s", iamName)
	tags := map[string]string{
		localClusterIDTagKey:  identityProvider.localClusterID,
		remoteClusterIDTagKey: string(options.Cluster),
		managedByTagKey:       managedByTagValue,
		identityTypeTagKey:    string(options.IdentityType),
	}
	if options.IdentityType == authv1beta1.ResourceSliceIdentityType {
		tags[consts.ResourceSliceNameLabelKey] = options.ResourceSlice.Name
	}

	if identityProvider.localAwsConfig.UseIAMRoles {
		return identityProvider.approveWithRole(ctx, options, iamName, username, organization, tags)
	}

	userArn, err := identityProvider.ensureIamUser(ctx, iamName, tags)
	if err != nil {
		klog.Error(err)
		return response, err
	}

	accessKey, err := identityProvider.ensureIamAccessKey(ctx, iamName)
	if err != nil {
		klog.Error(err)
		return response, err
	}

	if err = identityProvider.ensureConfigMap(ctx, userArn, username, organization); err != nil {
		klog.Error(err)
		return response, err
	}

	if err = identityProvider.storeRemoteIdentity(ctx, options, map[string][]byte{
		AwsAccessKeyIDSecretKey:     []byte(*accessKey.AccessKeyId),
		AwsSecretAccessKeySecretKey: []byte(*accessKey.SecretAccessKey),
		AwsIAMUserArnSecretKey:      []byte(userArn),
	}); err != nil {
		klog.Error(err)
		return response, err
	}

	return identityProvider.forgeResponse(&responsetypes.AwsIdentityResponse{
		IamUserArn:      userArn,
		AccessKeyID:     *accessKey.AccessKeyId,
		SecretAccessKey: *accessKey.SecretAccessKey,
	}), nil
}

func (identityProvider *iamIdentityProvider) ForgeAuthParams(ctx context.Context,
	options *SigningRequestOptions) (*authv1beta1.AuthParams, error) {
	resp, err := EnsureCertificate(ctx, identityProvider, options)
	if err != nil {
		return nil, err
	}

	var ca []byte
	if options.CAOverride != nil {
		ca = options.CAOverride
	} else {
		ca = resp.AwsIdentityResponse.EksClusterCertificateAuthorityData
	}

	var apiServer string
	if options.APIServerAddressOverride != "" {
		apiServer = options.APIServerAddressOverride
	} else {
		apiServer = resp.AwsIdentityResponse.EksClusterEndpoint
	}

	return &authv1beta1.AuthParams{
		CA:        ca,
		APIServer: apiServer,
		AwsConfig: &authv1beta1.AwsConfig{
			AwsUserArn:         resp.AwsIdentityResponse.IamUserArn,
			AwsRoleArn:         resp.AwsIdentityResponse.IamRoleArn,
			AwsAccessKeyID:     resp.AwsIdentityResponse.AccessKeyID,
			AwsSecretAccessKey: resp.AwsIdentityResponse.SecretAccessKey,
			AwsRegion:          resp.AwsIdentityResponse.Region,
			AwsClusterName:     resp.AwsIdentityResponse.EksClusterName,
		},
	}, nil
}

func (identityProvider *iamIdentityProvider) ensureIamUser(ctx context.Context,
	username string, tags map[string]string) (string, error) {
	createUser := &iam.CreateUserInput{
		UserName: aws.String(username),
		Tags:     forgeIamTags(tags),
	}

	createUserResult, err := identityProvider.iamSvc.CreateUserWithContext(ctx, createUser)
	if err != nil {
		// ignore already exists error
		if aerr, ok := err.(awserr.Error); ok { //nolint:errorlint // aws does not export a specific error type
			if aerr.Code() == iam.ErrCodeEntityAlreadyExistsException {
				klog.Warningf("IAM user %v already exists, Liqo will crate a new access key for it", username)

				user, err := identityProvider.getUser(ctx, username)
				if err != nil {
					klog.Error(err)
					return "", err
				}

				return *user.Arn, nil
			}
		}

		klog.Error(err)
		return "", err
	}

	return *createUserResult.User.Arn, nil
}

func (identityProvider *iamIdentityProvider) getUser(ctx context.Context, username string) (*iam.User, error) {
	getUserInput := &iam.GetUserInput{
		UserName: aws.String(username),
	}

	getUserOutput, err := identityProvider.iamSvc.GetUserWithContext(ctx, getUserInput)
	if err != nil {
		klog.Error(err)
		return nil, err
	}

	return getUserOutput.User, nil
}

func (identityProvider *iamIdentityProvider) ensureIamAccessKey(ctx context.Context, username string) (*iam.AccessKey, error) {
	createAccessKey := &iam.CreateAccessKeyInput{
		UserName: aws.String(username),
	}

	createAccessKeyResult, err := identityProvider.iamSvc.CreateAccessKeyWithContext(ctx, createAccessKey)
	if err == nil {
		return createAccessKeyResult.AccessKey, nil
	}

	// if the error is limit exceeded, we have to delete an existing access key
	if aerr, ok := err.(awserr.Error); ok { //nolint:errorlint // aws does not export a specific error type
		if aerr.Code() == iam.ErrCodeLimitExceededException {
			klog.Warningf("IAM user %v has reached the limit of access keys, Liqo will delete an existing access key", username)
			var accessKeyList *iam.ListAccessKeysOutput
			accessKeyList, err = identityProvider.iamSvc.ListAccessKeysWithContext(ctx, &iam.ListAccessKeysInput{
				UserName: aws.String(username),
			})
			if err != nil {
				klog.Error(err)
				return nil, err
			}

			if len(accessKeyList.AccessKeyMetadata) == 0 {
				klog.Error("no access key found")
				return nil, fmt.Errorf("no access key found")
			}
			for _, accessKey := range accessKeyList.AccessKeyMetadata {
				_, err = identityProvider.iamSvc.DeleteAccessKeyWithContext(ctx, &iam.DeleteAccessKeyInput{
					AccessKeyId: accessKey.AccessKeyId,
					UserName:    aws.String(username),
				})
				if err != nil {
					klog.Error(err)
					return nil, err
				}
			}

			createAccessKeyResult, err = identityProvider.iamSvc.CreateAccessKeyWithContext(ctx, createAccessKey)
		}
	}

	if err != nil {
		klog.Error(err)
		return nil, err
	}

	return createAccessKeyResult.AccessKey, nil
}

func (identityProvider *iamIdentityProvider) getEksClusterInfo(ctx context.Context) (*eks.Cluster, error) {
	describeCluster := &eks.DescribeClusterInput{
		Name: aws.String(identityProvider.localAwsConfig.AwsClusterName),
	}

	describeClusterResult, err := identityProvider.eksSvc.DescribeClusterWithContext(ctx, describeCluster)
	if err != nil {
		klog.Error(err)
		return nil, err
	}

	return describeClusterResult.Cluster, nil
}

func (identityProvider *iamIdentityProvider) ensureConfigMap(ctx context.Context, userArn, username, organization string) error {
	authCm := corev1.ConfigMap{}
	err := identityProvider.cl.Get(ctx, types.NamespacedName{
		Namespace: namespaceKubeSystem,
		Name:      awsAuthConfigMapName,
	}, &authCm)
	if err != nil {
		klog.Error(err)
		return err
	}

	var users []mapUser
	err = yaml.Unmarshal([]byte(authCm.Data[awsAuthConfigMapUsersKey]), &users)
	if err != nil {
		klog.Error(err)
		return err
	}

	if containsUser(users, userArn) {
		klog.V(4).Infof("the map %v already contains userARN %s (user: %s, organization: %s)", awsAuthConfigMapName, userArn, username, organization)
		return nil
	}

	users = append(users, mapUser{
		UserArn:  userArn,
		Username: username,
		Groups: []string{
			organization,
		},
	})

	bytes, err := yaml.Marshal(users)
	if err != nil {
		klog.Error(err)
		return err
	}

	authCm.Data[awsAuthConfigMapUsersKey] = string(bytes)
	err = identityProvider.cl.Update(ctx, &authCm)
	if err != nil {
		klog.Error(err)
		return err
	}

	return nil
}

func containsUser(currentUsers []mapUser, userArn string) bool {
	for i := range currentUsers {
		if currentUsers[i].UserArn == userArn {
			return true
		}
	}
	return false
}

// storeRemoteIdentity stores the issued identity in a Secret in the TenantNamespace, replacing the previous one.
func (identityProvider *iamIdentityProvider) storeRemoteIdentity(ctx context.Context,
	options *SigningRequestOptions, identity map[string][]byte) error {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      remoteCertificateSecretName(options),
			Namespace: options.TenantNamespace,
		},
	}

	_, err := resource.CreateOrUpdate(ctx, identityProvider.cl, secret, func() error {
		if secret.Labels == nil {
			secret.Labels = map[string]string{}
		}
		secret.Labels[consts.RemoteClusterID] = string(options.Cluster)

		secret.Data = maps.Clone(identity)
		secret.Data[csrSecretKey] = options.SigningRequest
		return nil
	})
	return err
}

func forgeIamTags(tags map[string]string) []*iam.Tag {
	iamTags := make([]*iam.Tag, 0, len(tags))
	for k, v := range tags {
		iamTags = append(iamTags, &iam.Tag{Key: aws.String(k), Value: aws.String(v)})
	}
	return iamTags
}
