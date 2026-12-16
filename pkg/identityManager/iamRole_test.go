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
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/awserr"
	"github.com/aws/aws-sdk-go/aws/credentials"
	"github.com/aws/aws-sdk-go/aws/request"
	"github.com/aws/aws-sdk-go/aws/session"
	"github.com/aws/aws-sdk-go/service/eks"
	"github.com/aws/aws-sdk-go/service/eks/eksiface"
	"github.com/aws/aws-sdk-go/service/iam"
	"github.com/aws/aws-sdk-go/service/iam/iamiface"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	authv1beta1 "github.com/liqotech/liqo/apis/authentication/v1beta1"
	"github.com/liqotech/liqo/pkg/utils/args"
)

// fakeIAM keeps the roles in memory, and panics on any call not expected when using roles (e.g., CreateUser).
type fakeIAM struct {
	iamiface.IAMAPI
	roles map[string]*iam.Role
	calls int
}

func (f *fakeIAM) CreateRoleWithContext(_ context.Context, in *iam.CreateRoleInput, _ ...request.Option) (*iam.CreateRoleOutput, error) {
	f.calls++
	if _, ok := f.roles[*in.RoleName]; ok {
		return nil, awserr.New(iam.ErrCodeEntityAlreadyExistsException, "exists", nil)
	}
	f.roles[*in.RoleName] = &iam.Role{
		Arn:                      aws.String("arn:aws:iam::111122223333:role/" + *in.RoleName),
		AssumeRolePolicyDocument: in.AssumeRolePolicyDocument,
		Tags:                     in.Tags,
	}
	return &iam.CreateRoleOutput{Role: f.roles[*in.RoleName]}, nil
}

func (f *fakeIAM) GetRoleWithContext(_ context.Context, in *iam.GetRoleInput, _ ...request.Option) (*iam.GetRoleOutput, error) {
	return &iam.GetRoleOutput{Role: f.roles[*in.RoleName]}, nil
}

func (f *fakeIAM) UpdateAssumeRolePolicyWithContext(_ context.Context,
	in *iam.UpdateAssumeRolePolicyInput, _ ...request.Option) (*iam.UpdateAssumeRolePolicyOutput, error) {
	f.roles[*in.RoleName].AssumeRolePolicyDocument = in.PolicyDocument
	return &iam.UpdateAssumeRolePolicyOutput{}, nil
}

type accessEntry struct {
	username string
	groups   []string
}

type fakeEKS struct {
	eksiface.EKSAPI
	entries map[string]accessEntry
}

func (f *fakeEKS) CreateAccessEntryWithContext(_ context.Context,
	in *eks.CreateAccessEntryInput, _ ...request.Option) (*eks.CreateAccessEntryOutput, error) {
	if _, ok := f.entries[*in.PrincipalArn]; ok {
		return nil, &eks.ResourceInUseException{}
	}
	f.entries[*in.PrincipalArn] = accessEntry{username: *in.Username, groups: aws.StringValueSlice(in.KubernetesGroups)}
	return &eks.CreateAccessEntryOutput{}, nil
}

func (f *fakeEKS) UpdateAccessEntryWithContext(_ context.Context,
	in *eks.UpdateAccessEntryInput, _ ...request.Option) (*eks.UpdateAccessEntryOutput, error) {
	f.entries[*in.PrincipalArn] = accessEntry{username: *in.Username, groups: aws.StringValueSlice(in.KubernetesGroups)}
	return &eks.UpdateAccessEntryOutput{}, nil
}

var _ = Describe("IAM roles", func() {
	const (
		principal = "arn:aws:iam::444455556666:role/consumer"
		tenantNs  = "liqo-tenant-consumer"
	)

	Context("issuing an identity", func() {
		var (
			iamSvc   *fakeIAM
			eksSvc   *fakeEKS
			config   *LocalAwsConfig
			provider *iamIdentityProvider
			opts     *SigningRequestOptions
		)

		BeforeEach(func() {
			iamSvc = &fakeIAM{roles: map[string]*iam.Role{}}
			eksSvc = &fakeEKS{entries: map[string]accessEntry{}}
			config = &LocalAwsConfig{
				AwsRegion: "us-west-2", AwsClusterName: "provider", AwsClusterEndpoint: "https://provider.example.com",
				UseIAMRoles:       true,
				TrustedPrincipals: args.StringMap{StringMap: map[string]string{"consumer": principal}},
			}
			provider = &iamIdentityProvider{
				localAwsConfig: config, localClusterID: "provider", iamSvc: iamSvc, eksSvc: eksSvc,
				cl: fake.NewClientBuilder().Build(),
			}
			opts = &SigningRequestOptions{
				Cluster: "consumer", TenantNamespace: tenantNs, Name: "consumer",
				IdentityType: authv1beta1.ControlPlaneIdentityType, SigningRequest: []byte("csr"),
			}
		})

		It("creates a role trusting only the consumer, mapped to its Kubernetes user and group", func() {
			params, err := provider.ForgeAuthParams(ctx, opts)
			Expect(err).ToNot(HaveOccurred())

			Expect(params.AwsConfig.AwsRoleArn).To(HavePrefix("arn:aws:iam::111122223333:role/liqo-"))
			Expect(params.AwsConfig.AwsAccessKeyID).To(BeEmpty())
			Expect(params.AwsConfig.AwsSecretAccessKey).To(BeEmpty())
			Expect(params.AwsConfig.AwsClusterName).To(Equal("provider"))
			Expect(params.APIServer).To(Equal("https://provider.example.com"))

			Expect(iamSvc.roles).To(HaveLen(1))
			for _, role := range iamSvc.roles {
				Expect(*role.AssumeRolePolicyDocument).To(MatchJSON(fmt.Sprintf(`{"Version": "2012-10-17", "Statement": [{
					"Effect": "Allow", "Principal": {"AWS": %q}, "Action": ["sts:AssumeRole", "sts:TagSession"]}]}`, principal)))
			}
			Expect(eksSvc.entries).To(Equal(map[string]accessEntry{
				params.AwsConfig.AwsRoleArn: {username: "consumer", groups: []string{"liqo.io"}},
			}))
		})

		It("reuses the stored identity while the configuration does not change", func() {
			first, err := provider.ForgeAuthParams(ctx, opts)
			Expect(err).ToNot(HaveOccurred())
			second, err := provider.ForgeAuthParams(ctx, opts)
			Expect(err).ToNot(HaveOccurred())

			Expect(second).To(Equal(first))
			Expect(iamSvc.calls).To(Equal(1))
		})

		It("updates the trust policy when the trusted principal changes", func() {
			_, err := provider.ForgeAuthParams(ctx, opts)
			Expect(err).ToNot(HaveOccurred())

			config.TrustedPrincipals.StringMap["consumer"] = principal + "-new"
			_, err = provider.ForgeAuthParams(ctx, opts)
			Expect(err).ToNot(HaveOccurred())

			Expect(iamSvc.roles).To(HaveLen(1))
			for _, role := range iamSvc.roles {
				Expect(*role.AssumeRolePolicyDocument).To(ContainSubstring(principal + `-new"`))
			}
		})

		It("replaces an access key issued before the roles were enabled", func() {
			secret := &corev1.Secret{Data: map[string][]byte{
				AwsAccessKeyIDSecretKey: []byte("id"), AwsSecretAccessKeySecretKey: []byte("key"), AwsIAMUserArnSecretKey: []byte("arn"),
			}}
			secret.Name, secret.Namespace = remoteCertificateSecretName(opts), tenantNs
			Expect(provider.cl.Create(ctx, secret)).To(Succeed())

			params, err := provider.ForgeAuthParams(ctx, opts)
			Expect(err).ToNot(HaveOccurred())
			Expect(params.AwsConfig.AwsRoleArn).ToNot(BeEmpty())
			Expect(params.AwsConfig.AwsAccessKeyID).To(BeEmpty())

			Expect(provider.cl.Get(ctx, client.ObjectKeyFromObject(secret), secret)).To(Succeed())
			Expect(secret.Data).ToNot(HaveKey(AwsAccessKeyIDSecretKey))
			Expect(secret.Data).ToNot(HaveKey(AwsSecretAccessKeySecretKey))
		})

		It("fails when no principal is configured for the consumer", func() {
			opts.Cluster = "unknown"
			_, err := provider.ForgeAuthParams(ctx, opts)
			Expect(err).To(MatchError(ContainSubstring(`no trusted AWS principal configured for cluster "unknown"`)))
			Expect(iamSvc.roles).To(BeEmpty())
		})

		It("refuses to take over a role it does not manage", func() {
			_, err := provider.ForgeAuthParams(ctx, opts)
			Expect(err).ToNot(HaveOccurred())
			for _, role := range iamSvc.roles {
				role.Tags = nil
			}

			opts.IsRenew = true
			_, err = provider.ForgeAuthParams(ctx, opts)
			Expect(err).To(MatchError(ContainSubstring("not managed by Liqo")))
		})
	})

	It("generates a token with the temporary credentials of the role", func() {
		const roleArn = "arn:aws:iam::111122223333:role/liqo-test"
		var assumed string
		sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assumed = r.FormValue("RoleArn")
			fmt.Fprint(w, `<AssumeRoleResponse><AssumeRoleResult><Credentials><AccessKeyId>TEMPORARY</AccessKeyId>
				<SecretAccessKey>secret</SecretAccessKey><SessionToken>session</SessionToken>
				<Expiration>2100-01-01T00:00:00Z</Expiration></Credentials></AssumeRoleResult></AssumeRoleResponse>`)
		}))
		defer sts.Close()

		sess, err := session.NewSession(&aws.Config{
			Region: aws.String("us-west-2"), Endpoint: aws.String(sts.URL),
			Credentials: credentials.NewStaticCredentials("POD", "secret", ""),
		})
		Expect(err).ToNot(HaveOccurred())

		tok, err := getSessionBearerToken(assumeRole(sess, roleArn), "provider")
		Expect(err).ToNot(HaveOccurred())
		Expect(assumed).To(Equal(roleArn))

		signedURL, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(tok.Token, "k8s-aws-v1."))
		Expect(err).ToNot(HaveOccurred())
		Expect(string(signedURL)).To(ContainSubstring("X-Amz-Credential=TEMPORARY"))
		Expect(string(signedURL)).To(ContainSubstring("X-Amz-Security-Token=session"))
	})

	DescribeTable("selecting and validating the configuration",
		func(config LocalAwsConfig, empty, valid bool) {
			Expect(config.IsEmpty()).To(Equal(empty))
			if valid {
				Expect(config.Validate()).To(Succeed())
			} else {
				Expect(config.Validate()).ToNot(Succeed())
			}
		},
		Entry("not on EKS", LocalAwsConfig{}, true, true),
		Entry("region and cluster only", LocalAwsConfig{AwsRegion: "r", AwsClusterName: "c"}, true, true),
		Entry("access key", LocalAwsConfig{AwsRegion: "r", AwsClusterName: "c", AwsAccessKeyID: "i", AwsSecretAccessKey: "k"}, false, true),
		Entry("roles", LocalAwsConfig{AwsRegion: "r", AwsClusterName: "c", UseIAMRoles: true}, false, true),
		Entry("roles without region", LocalAwsConfig{AwsClusterName: "c", UseIAMRoles: true}, true, false),
		Entry("roles with half an access key",
			LocalAwsConfig{AwsRegion: "r", AwsClusterName: "c", UseIAMRoles: true, AwsAccessKeyID: "i"}, false, false),
	)
})
