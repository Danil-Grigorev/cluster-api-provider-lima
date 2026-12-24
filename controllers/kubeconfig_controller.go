/*
Copyright 2026 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controllers

import (
	"context"
	"fmt"
	"maps"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	controllerutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"k8s.io/client-go/tools/clientcmd"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/patch"
	capiutilsecret "sigs.k8s.io/cluster-api/util/secret"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
)

// noProxySecretSuffix is appended to the kubeconfig secret name to form the
// proxy-free copy of it.
const noProxySecretSuffix = "-no-proxy"

// noProxyLabel marks the plain proxy-free kubeconfig secret copy.
const noProxyLabel = "no-proxy"

var (
	// workloadKubeconfigLabelSelector matches secrets carrying the cluster name label.
	workloadKubeconfigLabelSelector predicate.Predicate
	// workloadKubeconfigNameSelector matches only secrets named after a cluster
	// kubeconfig secret (<cluster>-kubeconfig)
	workloadKubeconfigNameSelector = predicate.NewPredicateFuncs(func(obj client.Object) bool {
		_, purpose, err := capiutilsecret.ParseSecretName(obj.GetName())
		if err != nil {
			return false
		}

		return purpose == capiutilsecret.Kubeconfig
	})
)

func init() {
	var err error

	workloadKubeconfigLabelSelector, err = predicate.LabelSelectorPredicate(metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{
			{
				Key:      clusterv1.ClusterNameLabel,
				Operator: metav1.LabelSelectorOpExists,
			},
		},
	})
	utilruntime.Must(err)
}

// WorkloadKubeconfigReconciler adds a proxy-url to lima agent for controller
// and a -no-proxy sibling keeps the plain kubeconfig for clients that
// have a route (local usage)
type WorkloadKubeconfigReconciler struct {
	client.Client
	ProxyURL string
}

// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch

// Reconcile patches the proxy-url into the workload cluster kubeconfig and
// syncs its plain -no-proxy sibling.
func (r *WorkloadKubeconfigReconciler) Reconcile(ctx context.Context, s *corev1.Secret) (_ ctrl.Result, reterr error) {
	log := log.FromContext(ctx)

	ph, err := patch.NewHelper(s, r.Client)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to create patch helper for secret %s: %w", client.ObjectKeyFromObject(s), err)
	}

	defer func() {
		if err := ph.Patch(ctx, s); err != nil {
			log.Error(err, "failed to patch the workload kubeconfig secret")
			reterr = err
		}
	}()

	kubeconfig, err := clientcmd.Load(s.Data[capiutilsecret.KubeconfigDataName])
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to parse the kubeconfig of secret %s: %w", client.ObjectKeyFromObject(s), err)
	}

	plainConfig := kubeconfig.DeepCopy()
	for _, cluster := range plainConfig.Clusters {
		cluster.ProxyURL = ""
	}

	plain, err := clientcmd.Write(*plainConfig)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to encode the plain kubeconfig of secret %s: %w", client.ObjectKeyFromObject(s), err)
	}

	if err := r.syncPlainSecret(ctx, s, plain); err != nil {
		return ctrl.Result{}, err
	}

	proxied := kubeconfig.DeepCopy()
	for _, cluster := range proxied.Clusters {
		cluster.ProxyURL = r.ProxyURL
	}

	out, err := clientcmd.Write(*proxied)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to re-encode the kubeconfig of secret %s: %w", client.ObjectKeyFromObject(s), err)
	}

	s.Data[capiutilsecret.KubeconfigDataName] = out

	return ctrl.Result{}, nil
}

// syncPlainSecret keeps the proxy-free kubeconfig secret of the cluster in step.
func (r *WorkloadKubeconfigReconciler) syncPlainSecret(ctx context.Context, s *corev1.Secret, plain []byte) error {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      s.Name + noProxySecretSuffix,
			Namespace: s.Namespace,
		},
	}

	_, err := controllerutil.CreateOrPatch(ctx, r.Client, secret, func() error {
		secret.Data = maps.Clone(s.Data)
		if secret.Data == nil {
			secret.Data = map[string][]byte{}
		}

		secret.Data[capiutilsecret.KubeconfigDataName] = plain

		secret.Labels = maps.Clone(s.Labels)
		if secret.Labels == nil {
			secret.Labels = map[string]string{}
		}

		secret.Labels[noProxyLabel] = "true"
		secret.OwnerReferences = s.OwnerReferences

		return nil
	})

	return err
}

// SetupWithManager registers the controller with the manager.
func (r *WorkloadKubeconfigReconciler) SetupWithManager(ctx context.Context, mgr ctrl.Manager) error {
	log := log.FromContext(ctx)

	return ctrl.NewControllerManagedBy(mgr).
		For(&corev1.Secret{}, builder.WithPredicates(
			workloadKubeconfigLabelSelector,
			workloadKubeconfigNameSelector,
			predicate.ResourceVersionChangedPredicate{},
			predicate.NewPredicateFuncs(func(secret client.Object) bool {
				clusterName := secret.GetLabels()[clusterv1.ClusterNameLabel]
				cluster := &clusterv1.Cluster{}

				key := client.ObjectKey{Namespace: secret.GetNamespace(), Name: clusterName}
				if err := r.Get(ctx, key, cluster); err != nil && !apierrors.IsNotFound(err) {
					log.Error(err, "failed to get cluster for workload kubeconfig secret", "cluster", key)
				}

				return cluster.Spec.InfrastructureRef.GroupKind() == infrav1alpha1.GroupVersion.WithKind(infrav1alpha1.LimaClusterKind).GroupKind()
			}))).
		Complete(reconcile.AsReconciler(r.Client, r))
}
