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
	"errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/cluster-api/util/patch"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
	"sigs.k8s.io/cluster-api/util/conditions"
)

// MachineFinalizer keeps the LimaMachine until its Lima instance is gone.
const MachineFinalizer = "limamachine.infrastructure.x-k8s.io"

// busyRetryDelay is how often to requeue while a Lima operation is in flight.
const busyRetryDelay = 5 * time.Second

// LimaMachineReconciler provisions and deletes Lima instances for LimaMachine objects.
type LimaMachineReconciler struct {
	client.Client
	Scheme     *runtime.Scheme
	LimaClient limactl.Client
}

// +kubebuilder:rbac:groups=infrastructure.x-k8s.io,resources=limamachines,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infrastructure.x-k8s.io,resources=limamachines/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.x-k8s.io,resources=limamachines/finalizers,verbs=update

func (r *LimaMachineReconciler) Reconcile(ctx context.Context, limamachine *infrav1alpha1.LimaMachine) (_ ctrl.Result, reterr error) {
	log := log.FromContext(ctx)

	helper, err := patch.NewHelper(limamachine, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	defer func() {
		if patchErr := helper.Patch(ctx, limamachine); patchErr != nil {
			log.Error(patchErr, "Failed to patch LimaMachine")
			if reterr == nil {
				reterr = patchErr
			}
		}
	}()

	if !limamachine.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, limamachine)
	}

	if !controllerutil.ContainsFinalizer(limamachine, MachineFinalizer) {
		controllerutil.AddFinalizer(limamachine, MachineFinalizer)
		return ctrl.Result{}, nil
	}

	name := InstanceName(limamachine)
	st, err := r.LimaClient.GetStatus(ctx, name)
	if err != nil {
		return ctrl.Result{}, err
	}

	failed := st.OperationFailed()
	if failed {
		setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, st.OperationErrorMessage())
		log.Error(errors.New(st.OperationErrorMessage()), "Lima operation failed", "instance", name, "action", st.Operation.Action)
		return ctrl.Result{}, fmt.Errorf("get status failed: %s", st.OperationErrorMessage())
	}

	if st.OperationInProgress() {
		setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonCreating, fmt.Sprintf("Lima %q operation is in progress", st.Operation.Action))
		log.Info("Lima operation in progress, requeuing", "instance", name, "action", st.Operation.Action, "retryAfter", busyRetryDelay)
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}

	if st.Instance == nil {
		setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonCreating, "creating Lima instance")
		log.Info("Creating Lima instance", "instance", name)
		if err := r.LimaClient.Start(ctx, name, limactl.StartRequest{
			Template: limamachine.Spec.Image,
			CPUs:     limamachine.Spec.Resources.CPUs,
			Memory:   quantityToGiB(limamachine.Spec.Resources.Memory),
			Disk:     quantityToGiB(limamachine.Spec.Resources.Disk),
		}); err != nil {
			if errors.Is(err, limactl.ErrBusy) {
				log.Info("Lima instance is busy, requeuing", "instance", name, "retryAfter", busyRetryDelay)
				return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
			}
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}

	if !limactl.IsRunning(st.Instance) {
		setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonNotRunning, fmt.Sprintf("Lima instance %q is not running (status: %s)", name, st.Instance.Status))
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}

	providerID := fmt.Sprintf("lima://%s", name)
	limamachine.Status.ProviderID = &providerID
	setReadyCondition(limamachine, metav1.ConditionTrue, infrav1alpha1.ReasonRunning, "Lima instance is running")
	return ctrl.Result{}, nil
}

// reconcileDelete removes the Lima instance and drops the finalizer once the instance is really gone.
func (r *LimaMachineReconciler) reconcileDelete(ctx context.Context, limamachine *infrav1alpha1.LimaMachine) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	if !controllerutil.ContainsFinalizer(limamachine, MachineFinalizer) {
		return ctrl.Result{}, nil
	}

	name := InstanceName(limamachine)
	log.Info("Deleting Lima instance", "instance", name)
	if err := r.LimaClient.Delete(ctx, name); err != nil {
		if errors.Is(err, limactl.ErrBusy) {
			log.Info("Lima instance is busy, requeuing delete", "instance", name, "retryAfter", busyRetryDelay)
			return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
		}
		return ctrl.Result{}, err
	}
	// Only drop the finalizer once the instance is really gone, otherwise a host-side delete failure orphans the VM.
	st, err := r.LimaClient.GetStatus(ctx, name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if st.Instance != nil {
		log.Info("Lima instance deletion in progress, requeuing", "instance", name, "retryAfter", busyRetryDelay)
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}
	controllerutil.RemoveFinalizer(limamachine, MachineFinalizer)
	return ctrl.Result{}, nil
}

// setReadyCondition sets the Ready condition and mirrors it into Status.Ready, which the core Machine controller consumes.
func setReadyCondition(limamachine *infrav1alpha1.LimaMachine, status metav1.ConditionStatus, reason, message string) {
	conditions.Set(limamachine, metav1.Condition{
		Type:    infrav1alpha1.ReadyCondition,
		Status:  status,
		Reason:  reason,
		Message: message,
	})
	limamachine.Status.Ready = status == metav1.ConditionTrue
}

func (r *LimaMachineReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1alpha1.LimaMachine{}).
		Complete(reconcile.AsReconciler(r.Client, r))
}

// InstanceName derives the Lima instance name from the object's namespace and name.
func InstanceName(limamachine *infrav1alpha1.LimaMachine) string {
	return limactl.SanitizeInstanceName(limamachine.Namespace, limamachine.Name)
}

var oneGiB = resource.MustParse("1Gi")

// quantityToGiB converts a quantity to GiB; nil means "use the Lima template default".
func quantityToGiB(q *resource.Quantity) float32 {
	if q == nil {
		return 0
	}
	return float32(q.Value() / oneGiB.Value())
}
