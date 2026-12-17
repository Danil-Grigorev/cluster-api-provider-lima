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
	"net"
	"net/url"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"k8s.io/client-go/tools/clientcmd"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/patch"
	capiutilsecret "sigs.k8s.io/cluster-api/util/secret"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
)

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

// WorkloadKubeconfigReconciler keeps the proxy-url of the workload cluster
// kubeconfig secret in sync with the configured proxy URL, and its server
// with the control plane machine's current address, so clients that cannot
// route to the VM network reach the workload API through the host-side
// lima-agent.
type WorkloadKubeconfigReconciler struct {
	client.Client
	ProxyURL string
}

// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limamachines,verbs=get;list;watch

// Reconcile patches the proxy-url and the current control-plane endpoint into the workload cluster kubeconfig.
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

	endpointIP, err := r.controlPlaneEndpointIP(ctx, s)
	if err != nil {
		return ctrl.Result{}, err
	}

	for _, cluster := range kubeconfig.Clusters {
		cluster.ProxyURL = r.ProxyURL

		server, err := refreshServerHost(cluster.Server, endpointIP)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to refresh the kubeconfig server of secret %s: %w", client.ObjectKeyFromObject(s), err)
		}

		cluster.Server = server
	}

	out, err := clientcmd.Write(*kubeconfig)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to re-encode the kubeconfig of secret %s: %w", client.ObjectKeyFromObject(s), err)
	}

	s.Data[capiutilsecret.KubeconfigDataName] = out

	return ctrl.Result{}, nil
}

// controlPlaneEndpointIP returns the internal IP of the cluster's single
// control-plane machine, empty when the cluster has none or several.
// It is derived from the LimaMachine statuses, which track the instance
// addresses of the attached networks.
func (r *WorkloadKubeconfigReconciler) controlPlaneEndpointIP(ctx context.Context, s *corev1.Secret) (string, error) {
	clusterName := s.GetLabels()[clusterv1.ClusterNameLabel]
	if clusterName == "" {
		return "", nil
	}

	machines := &infrav1alpha1.LimaMachineList{}
	if err := r.List(ctx, machines,
		client.InNamespace(s.GetNamespace()),
		client.MatchingLabels{
			clusterv1.ClusterNameLabel:         clusterName,
			clusterv1.MachineControlPlaneLabel: "",
		},
	); err != nil {
		return "", fmt.Errorf("failed to list the control-plane machines of cluster %q: %w", clusterName, err)
	}

	ips := []string{}

	for _, machine := range machines.Items {
		for _, addr := range machine.Status.Addresses {
			if addr.Type == clusterv1.MachineInternalIP {
				ips = append(ips, addr.Address)
			}
		}
	}

	slices.Sort(ips)

	ips = slices.Compact(ips)
	if len(ips) != 1 {
		return "", nil
	}

	return ips[0], nil
}

// refreshServerHost repoints an IP-pinned kubeconfig server at the current
// endpoint IP, keeping scheme, port and path; other servers are returned
// unchanged.
func refreshServerHost(server, ip string) (string, error) {
	if ip == "" {
		return server, nil
	}

	u, err := url.Parse(server)
	if err != nil {
		return "", fmt.Errorf("failed to parse the kubeconfig server URL %q: %w", server, err)
	}

	if net.ParseIP(u.Hostname()) == nil {
		return server, nil
	}

	port := u.Port()

	u.Host = ip
	if port != "" {
		u.Host = net.JoinHostPort(ip, port)
	}

	return u.String(), nil
}

// kubeconfigSecretsForMachine maps a LimaMachine to the workload kubeconfig
// secret of its cluster, so endpoint changes re-run the kubeconfig patch.
func (r *WorkloadKubeconfigReconciler) kubeconfigSecretsForMachine(_ context.Context, obj client.Object) []reconcile.Request {
	clusterName := obj.GetLabels()[clusterv1.ClusterNameLabel]
	if clusterName == "" {
		return nil
	}

	return []reconcile.Request{{
		NamespacedName: client.ObjectKey{
			Namespace: obj.GetNamespace(),
			Name:      clusterName + "-" + string(capiutilsecret.Kubeconfig),
		},
	}}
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
		Watches(&infrav1alpha1.LimaMachine{}, handler.EnqueueRequestsFromMapFunc(r.kubeconfigSecretsForMachine)).
		Complete(reconcile.AsReconciler(r.Client, r))
}
