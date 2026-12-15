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

package forge_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"

	authv1beta1 "github.com/liqotech/liqo/apis/authentication/v1beta1"
	identitymanager "github.com/liqotech/liqo/pkg/identityManager"
	"github.com/liqotech/liqo/pkg/liqo-controller-manager/authentication/forge"
)

var _ = Describe("The MutateKubeconfigSecret function, with an AWS identity", func() {
	const roleArn = "arn:aws:iam::111122223333:role/liqo-test"

	mutate := func(secret *corev1.Secret, awsConfig *authv1beta1.AwsConfig) {
		identity := &authv1beta1.Identity{Spec: authv1beta1.IdentitySpec{
			ClusterID:  "provider",
			AuthParams: authv1beta1.AuthParams{APIServer: "https://provider.example.com", AwsConfig: awsConfig},
		}}
		ExpectWithOffset(1, forge.MutateKubeconfigSecret(secret, identity, nil, nil)).To(Succeed())
	}

	It("should remove the access key when switching to a role", func() {
		secret := &corev1.Secret{Data: map[string][]byte{
			identitymanager.AwsAccessKeyIDSecretKey:     []byte("id"),
			identitymanager.AwsSecretAccessKeySecretKey: []byte("key"),
			identitymanager.AwsIAMUserArnSecretKey:      []byte("user"),
		}}
		mutate(secret, &authv1beta1.AwsConfig{AwsRoleArn: roleArn, AwsRegion: "us-west-2", AwsClusterName: "provider"})

		Expect(secret.StringData).To(Equal(map[string]string{
			identitymanager.AwsIAMRoleArnSecretKey:   roleArn,
			identitymanager.AwsRegionSecretKey:       "us-west-2",
			identitymanager.AwsEKSClusterIDSecretKey: "provider",
		}))
		Expect(secret.Data).To(HaveLen(1), "only the kubeconfig should be left")
	})

	It("should remove the role when switching to an access key", func() {
		secret := &corev1.Secret{Data: map[string][]byte{identitymanager.AwsIAMRoleArnSecretKey: []byte(roleArn)}}
		mutate(secret, &authv1beta1.AwsConfig{AwsAccessKeyID: "id", AwsSecretAccessKey: "key", AwsUserArn: "user"})

		Expect(secret.Data).ToNot(HaveKey(identitymanager.AwsIAMRoleArnSecretKey))
		Expect(secret.StringData).To(HaveKeyWithValue(identitymanager.AwsAccessKeyIDSecretKey, "id"))
		Expect(secret.StringData).To(HaveKeyWithValue(identitymanager.AwsSecretAccessKeySecretKey, "key"))
	})
})
