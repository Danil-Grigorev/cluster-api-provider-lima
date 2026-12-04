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

	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	infrav1beta1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1beta1"
)

// LimaClusterReconciler reconciles a LimaCluster object.
//
// TODO: implement cluster-level reconciliation (e.g. shared networks,
// registry mirror configuration) if the provider needs it. For now the
// object exists for parity with CAPD's DockerCluster.
type LimaClusterReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=infrastructure.x-k8s.io,resources=limaclusters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infrastructure.x-k8s.io,resources=limaclusters/status,verbs=get;update;patch

// Reconcile is a no-op for now.
func (r *LimaClusterReconciler) Reconcile(_ context.Context, _ *infrav1beta1.LimaCluster) (ctrl.Result, error) {
	return ctrl.Result{}, nil
}

// SetupWithManager registers the controller with the manager.
func (r *LimaClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1beta1.LimaCluster{}).
		Complete(reconcile.AsReconciler(r.Client, r))
}
