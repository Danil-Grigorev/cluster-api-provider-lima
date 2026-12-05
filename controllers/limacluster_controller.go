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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/cluster-api/util/patch"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"sigs.k8s.io/cluster-api/util"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/cluster-api/util/finalizers"
)

// ClusterFinalizer keeps the LimaCluster until any cluster-level host
// resources are gone.
const ClusterFinalizer = "limacluster.infrastructure.cluster.x-k8s.io"

// LimaClusterReconciler reconciles a LimaCluster object. No cluster-level
// provisioning logic is implemented yet; the controller only manages the
// finalizer and the Initialization.Provisioned status field.
type LimaClusterReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limaclusters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limaclusters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limaclusters/finalizers,verbs=update

func (r *LimaClusterReconciler) Reconcile(ctx context.Context, limacluster *infrav1alpha1.LimaCluster) (_ ctrl.Result, reterr error) {
	log := log.FromContext(ctx)

	helper, err := patch.NewHelper(limacluster, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	defer func() {
		if patchErr := helper.Patch(ctx, limacluster); patchErr != nil {
			log.Error(patchErr, "Failed to patch LimaCluster")
			if reterr == nil {
				reterr = patchErr
			}
		}
	}()

	// Fetch the Cluster.
	cluster, err := util.GetOwnerCluster(ctx, r.Client, limacluster.ObjectMeta)
	if err != nil {
		return ctrl.Result{}, err
	}
	if cluster == nil {
		// Note: If ownerRef was not set, there is nothing to delete. Remove
		if !limacluster.DeletionTimestamp.IsZero() {
			controllerutil.RemoveFinalizer(limacluster, ClusterFinalizer)
			return ctrl.Result{}, nil
		}
		log.Info("Waiting for Cluster Controller to set OwnerRef on LimaCluster")
		return ctrl.Result{}, nil
	}

	if !limacluster.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, limacluster)
	}

	if finalizerAdded, err := finalizers.EnsureFinalizer(ctx, r.Client, limacluster, ClusterFinalizer); err != nil || finalizerAdded {
		return ctrl.Result{}, err
	}

	// No provisioning logic yet: the cluster counts as provisioned as
	// soon as it is accepted by the provider.
	setClusterReadyCondition(limacluster, metav1.ConditionTrue, infrav1alpha1.ReasonRunning, "LimaCluster is provisioned")
	return ctrl.Result{}, nil
}

// setClusterReadyCondition sets the Ready condition and mirrors it into
// Status.Initialization.Provisioned, following the LimaMachine controller pattern.
func setClusterReadyCondition(limacluster *infrav1alpha1.LimaCluster, status metav1.ConditionStatus, reason, message string) {
	conditions.Set(limacluster, metav1.Condition{
		Type:    infrav1alpha1.ReadyCondition,
		Status:  status,
		Reason:  reason,
		Message: message,
	})
	if status == metav1.ConditionTrue {
		limacluster.Status.Initialization.Provisioned = new(true)
	}
}

// reconcileDelete drops the finalizer once any cluster-level host
// resources are gone. There are none as of now, so the finalizer is
// removed immediately.
func (r *LimaClusterReconciler) reconcileDelete(_ context.Context, limacluster *infrav1alpha1.LimaCluster) (ctrl.Result, error) {
	controllerutil.RemoveFinalizer(limacluster, ClusterFinalizer)
	return ctrl.Result{}, nil
}

// SetupWithManager registers the controller with the manager.
func (r *LimaClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1alpha1.LimaCluster{}).
		Complete(reconcile.AsReconciler(r.Client, r))
}
