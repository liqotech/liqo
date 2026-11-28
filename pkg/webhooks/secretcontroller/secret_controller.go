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

package secretcontroller

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path"
	"time"

	adminssionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/liqotech/liqo/pkg/consts"
	"github.com/liqotech/liqo/pkg/utils/certificate"
)

const servingCertsDir = "/tmp/k8s-webhook-server/serving-certs/"

// webhookCertBundle contains the certificate material generated for the webhook server.
type webhookCertBundle struct {
	ca        []byte
	crt       []byte
	key       []byte
	notBefore time.Time
	notAfter  time.Time
}

// NewSecretReconciler returns a new SecretReconciler. Use a client with uncached reads:
// the Secret and webhook watches can observe updates in different orders.
func NewSecretReconciler(
	apiClient client.Client,
	s *runtime.Scheme,
	liqoNamespace, secretName string,
	recorder record.EventRecorder,
) *SecretReconciler {
	return &SecretReconciler{
		apiClient:       apiClient,
		Scheme:          s,
		liqoNamespace:   liqoNamespace,
		secretName:      secretName,
		servingCertsDir: servingCertsDir,

		eventRecorder: recorder,
	}
}

// SecretReconciler reconciles a Secret object.
type SecretReconciler struct {
	apiClient client.Client
	*runtime.Scheme

	liqoNamespace   string
	secretName      string
	servingCertsDir string

	eventRecorder record.EventRecorder
}

// cluster-role
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=admissionregistration.k8s.io,resources=mutatingwebhookconfigurations,verbs=get;list;watch;update
// +kubebuilder:rbac:groups=admissionregistration.k8s.io,resources=validatingwebhookconfigurations,verbs=get;list;watch;update

// Reconcile updates the serving certificates and their CA bundles from the same Secret.
func (r *SecretReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var secret corev1.Secret
	if err := r.apiClient.Get(ctx, req.NamespacedName, &secret); err != nil {
		if errors.IsNotFound(err) {
			klog.V(4).Infof("Secret %s not found", req.NamespacedName)
			return ctrl.Result{}, nil
		}
		klog.Error(err, "unable to get Secret")
		return ctrl.Result{}, err
	}

	requeueIn, err := handleSecret(ctx, r.apiClient, &secret, r.servingCertsDir)
	if err != nil {
		klog.Error(err, "unable to handle Secret")
		return ctrl.Result{}, err
	}

	return ctrl.Result{RequeueAfter: requeueIn}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *SecretReconciler) SetupWithManager(mgr ctrl.Manager) error {
	secretKey := client.ObjectKey{Namespace: r.liqoNamespace, Name: r.secretName}
	secretPredicate := predicate.NewPredicateFuncs(func(object client.Object) bool {
		return client.ObjectKeyFromObject(object) == secretKey
	})
	webhookConfigPredicate := predicate.NewPredicateFuncs(func(object client.Object) bool {
		return object.GetLabels()[consts.WebHookLabel] == consts.WebHookLabelValue
	})
	// Chart upgrades can add webhook entries without a CA bundle. Use the
	// Secret key so drift repair and certificate rotation share one reconcile path.
	enqueueSecret := handler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []reconcile.Request {
		return []reconcile.Request{{NamespacedName: secretKey}}
	})

	return ctrl.NewControllerManagedBy(mgr).Named(consts.CtrlSecretWebhook).
		For(&corev1.Secret{}, builder.WithPredicates(secretPredicate)).
		Watches(&adminssionregistrationv1.MutatingWebhookConfiguration{}, enqueueSecret, builder.WithPredicates(webhookConfigPredicate)).
		Watches(&adminssionregistrationv1.ValidatingWebhookConfiguration{}, enqueueSecret, builder.WithPredicates(webhookConfigPredicate)).
		Complete(r)
}

// HandleSecret handles the given Secret for webhooks. The client must use uncached reads.
func HandleSecret(ctx context.Context, cl client.Client, secret *corev1.Secret) (time.Duration, error) {
	return handleSecret(ctx, cl, secret, servingCertsDir)
}

func handleSecret(ctx context.Context, cl client.Client, secret *corev1.Secret, certDir string) (time.Duration, error) {
	requeueIn := time.Duration(0)

	if secret.Annotations == nil {
		return requeueIn, fmt.Errorf("no annotations found in Secret %s/%s", secret.Namespace, secret.Name)
	}
	serviceName, serviceNameOk := secret.Annotations[consts.WebhookServiceNameAnnotationKey]
	if !serviceNameOk {
		return requeueIn, fmt.Errorf("no service name found fot Secret %s/%s. Please, set the annotation %s",
			secret.Namespace, secret.Name, consts.WebhookServiceNameAnnotationKey)
	}

	if secret.Data == nil {
		secret.Data = make(map[string][]byte)
	}
	ca, caOk := secret.Data["ca"]
	tlsKey, tlsKeyOk := secret.Data["tls.key"]
	tlsCrt, tlsCrtOk := secret.Data["tls.crt"]

	shouldGenerate := !caOk || !tlsKeyOk || !tlsCrtOk ||
		len(ca) == 0 || len(tlsKey) == 0 || len(tlsCrt) == 0

	// Check if existing certificate requires renewal.
	if !shouldGenerate {
		shouldRenew, renewIn, err := certificate.ShouldRenewCertificate(tlsCrt)
		if err != nil {
			klog.Warningf("Unable to check webhook certificate renewal for Secret %s/%s, regenerating: %v",
				secret.Namespace, secret.Name, err)
			shouldGenerate = true
		} else {
			requeueIn = renewIn
			shouldGenerate = shouldRenew
		}
	}

	// if certificate is empty or needs renewal, generate a new one and update the Secret
	if shouldGenerate {
		klog.Infof("Generating new webhook certificate for Secret %s/%s", secret.Namespace, secret.Name)
		bundle, err := createWebhookCertBundle(serviceName, secret.Namespace)
		if err != nil {
			return requeueIn, fmt.Errorf("creating Webhook certificate bundle: %w", err)
		}
		ca, tlsCrt, tlsKey = bundle.ca, bundle.crt, bundle.key

		if err := updateSecretCerts(ctx, cl, secret, ca, tlsCrt, tlsKey); err != nil {
			return requeueIn, fmt.Errorf("enforcing generated secret: %w", err)
		}

		// Schedule the next check based on the freshly generated certificate.
		requeueIn = certificate.NextRenewalCheck(bundle.notBefore, bundle.notAfter)
		klog.Infof("Webhook certificate for Secret %s/%s generated successfully", secret.Namespace, secret.Name)
	}

	err := updateServerCerts(certDir, tlsCrt, tlsKey)
	if err != nil {
		return requeueIn, fmt.Errorf("updating server certs: %w", err)
	}

	err = patchWebhookCABundle(ctx, cl, ca)
	if err != nil {
		return requeueIn, fmt.Errorf("patching webhook CA bundle: %w", err)
	}

	return requeueIn, nil
}

func updateSecretCerts(ctx context.Context, cl client.Client, secret *corev1.Secret, ca, tlsCrt, tlsKey []byte) error {
	if secret.Data == nil {
		secret.Data = make(map[string][]byte)
	}
	secret.Data["ca"] = ca
	secret.Data["tls.crt"] = tlsCrt
	secret.Data["tls.key"] = tlsKey

	err := cl.Update(ctx, secret)
	if err != nil {
		return fmt.Errorf("updating Secret %s/%s: %w", secret.Namespace, secret.Name, err)
	}

	return nil
}

func updateServerCerts(certDir string, tlsCrt, tlsKey []byte) error {
	err := os.MkdirAll(certDir, 0o700)
	if err != nil {
		return fmt.Errorf("unable to create directory: %w", err)
	}
	err = writeFileIfChanged(path.Join(certDir, "tls.crt"), tlsCrt)
	if err != nil {
		return fmt.Errorf("unable to write certificate: %w", err)
	}
	err = writeFileIfChanged(path.Join(certDir, "tls.key"), tlsKey)
	if err != nil {
		return fmt.Errorf("unable to write file: %w", err)
	}

	return nil
}

func patchWebhookCABundle(ctx context.Context, cl client.Client, ca []byte) error {
	// Re-list on conflict to check the label and CA on the current resource version.
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		return syncWebhookCABundle(ctx, cl, ca)
	})
}

func syncWebhookCABundle(ctx context.Context, cl client.Client, ca []byte) error {
	whListOptions := client.ListOptions{
		LabelSelector: client.MatchingLabelsSelector{
			Selector: labels.SelectorFromSet(map[string]string{
				consts.WebHookLabel: consts.WebHookLabelValue,
			}),
		},
	}

	var mwhcList adminssionregistrationv1.MutatingWebhookConfigurationList
	if err := cl.List(ctx, &mwhcList, &whListOptions); err != nil {
		return fmt.Errorf("unable to list MutatingWebhookConfigurations: %w", err)
	}

	for i := range mwhcList.Items {
		config := &mwhcList.Items[i]
		changed := false
		for j := range config.Webhooks {
			hook := &config.Webhooks[j]
			if !bytes.Equal(hook.ClientConfig.CABundle, ca) {
				hook.ClientConfig.CABundle = ca
				changed = true
			}
		}
		// Skip no-op updates so the watch does not trigger another reconcile.
		if changed {
			if err := client.IgnoreNotFound(cl.Update(ctx, config)); err != nil {
				return fmt.Errorf("unable to update MutatingWebhookConfiguration %s: %w", config.Name, err)
			}
		}
	}

	var vwhcList adminssionregistrationv1.ValidatingWebhookConfigurationList
	if err := cl.List(ctx, &vwhcList, &whListOptions); err != nil {
		return fmt.Errorf("unable to list ValidatingWebhookConfigurations: %w", err)
	}

	for i := range vwhcList.Items {
		config := &vwhcList.Items[i]
		changed := false
		for j := range config.Webhooks {
			hook := &config.Webhooks[j]
			if !bytes.Equal(hook.ClientConfig.CABundle, ca) {
				hook.ClientConfig.CABundle = ca
				changed = true
			}
		}
		if changed {
			if err := client.IgnoreNotFound(cl.Update(ctx, config)); err != nil {
				return fmt.Errorf("unable to update ValidatingWebhookConfiguration %s: %w", config.Name, err)
			}
		}
	}

	return nil
}

// createWebhookCertBundle generates a new certificate bundle for the webhook and returns it.
func createWebhookCertBundle(serviceName, namespace string) (*webhookCertBundle, error) {
	priv, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		return nil, fmt.Errorf("failed to generate private key: %w", err)
	}

	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			Organization: []string{"liqo.io"},
		},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}

	certDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &priv.PublicKey, priv)
	if err != nil {
		return nil, fmt.Errorf("failed to create certificate: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})

	dnsNames := []string{
		serviceName, serviceName + "." + namespace, serviceName + "." + namespace + ".svc",
		serviceName + "." + namespace + ".svc.cluster.local"}
	commonName := serviceName + "." + namespace + ".svc.cluster.local"

	// server cert config
	notBefore := time.Now()
	notAfter := notBefore.AddDate(1, 0, 0)
	cert := &x509.Certificate{
		DNSNames:     dnsNames,
		SerialNumber: big.NewInt(1658),
		Subject: pkix.Name{
			CommonName:   commonName,
			Organization: []string{"liqo.io"},
		},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		SubjectKeyId: []byte{1, 2, 3, 4, 6},
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}

	// server private key
	serverPrivKey, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		return nil, fmt.Errorf("failed to generate private key: %w", err)
	}

	// sign the server cert
	serverCertBytes, err := x509.CreateCertificate(rand.Reader, cert, ca, &serverPrivKey.PublicKey, priv)
	if err != nil {
		return nil, fmt.Errorf("failed to create certificate: %w", err)
	}

	// PEM encode the  server cert and key
	serverCertPEM := new(bytes.Buffer)
	err = pem.Encode(serverCertPEM, &pem.Block{
		Type:  "CERTIFICATE",
		Bytes: serverCertBytes,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to encode server certificate: %w", err)
	}

	serverPrivKeyPEM := new(bytes.Buffer)
	err = pem.Encode(serverPrivKeyPEM, &pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(serverPrivKey),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to encode server private key: %w", err)
	}

	return &webhookCertBundle{
		ca:        certPEM,
		crt:       serverCertPEM.Bytes(),
		key:       serverPrivKeyPEM.Bytes(),
		notBefore: notBefore,
		notAfter:  notAfter,
	}, nil
}

// Do not rewrite serving certificates when a webhook reconciliation only repairs a CA bundle.
func writeFileIfChanged(filepath string, data []byte) error {
	current, err := os.ReadFile(filepath) //nolint:gosec // the file path is not user input
	if err == nil && bytes.Equal(current, data) {
		return nil
	}
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.WriteFile(filepath, data, 0o600)
}
