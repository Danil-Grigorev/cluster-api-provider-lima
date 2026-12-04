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
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/cluster-api/util/patch"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	infrav1beta1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1beta1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

// MachineFinalizer allows the provider to clean up the Lima instance
// before removing the LimaMachine from the cluster.
const MachineFinalizer = "limamachine.infrastructure.x-k8s.io"

// busyRetryDelay is how long to wait before re-checking the host when an
// operation is in flight or a request was rejected because another
// lima-agent operation is still running.
const busyRetryDelay = 5 * time.Second

// ConditionReady is set once the Lima instance is running.
const ConditionReady = "Ready"

// LimaMachineReconciler reconciles a LimaMachine object: it provisions
// and deletes Lima instances through limactl, similarly to how the
// Docker infrastructure provider provisions containers for CAPD.
type LimaMachineReconciler struct {
	client.Client
	Scheme     *runtime.Scheme
	LimaClient limactl.Client
}

// +kubebuilder:rbac:groups=infrastructure.x-k8s.io,resources=limamachines,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infrastructure.x-k8s.io,resources=limamachines/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.x-k8s.io,resources=limamachines/finalizers,verbs=update

// Reconcile ensures a Lima instance exists for the LimaMachine, or is
// removed when the LimaMachine is deleted.
func (r *LimaMachineReconciler) Reconcile(ctx context.Context, limamachine *infrav1beta1.LimaMachine) (_ ctrl.Result, reterr error) {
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

	// Handle deletion.
	if !limamachine.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(limamachine, MachineFinalizer) {
			name := InstanceName(limamachine)
			log.Info("Deleting Lima instance", "instance", name)
			if err := r.LimaClient.Delete(ctx, name, false); err != nil && !isInstanceNotFound(err) {
				if errors.Is(err, limactl.ErrBusy) {
					// Another operation (e.g. a start) is still in flight on the
					// instance; retry once it settles.
					log.Info("Lima instance is busy, requeuing delete", "instance", name, "retryAfter", busyRetryDelay)
					return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
				}
				return ctrl.Result{}, err
			}
			// The delete was accepted (or the instance is already gone).
			// Confirm it is really gone before dropping the finalizer, so a
			// delete that fails host-side does not orphan the VM.
			st, err := r.LimaClient.GetStatus(ctx, name)
			if err != nil {
				return ctrl.Result{}, err
			}
			if st.Exists {
				log.Info("Lima instance deletion in progress, requeuing", "instance", name, "retryAfter", busyRetryDelay)
				return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
			}
			controllerutil.RemoveFinalizer(limamachine, MachineFinalizer)
		}
		return ctrl.Result{}, nil
	}

	// Add the finalizer if it does not exist.
	if !controllerutil.ContainsFinalizer(limamachine, MachineFinalizer) {
		controllerutil.AddFinalizer(limamachine, MachineFinalizer)
		return ctrl.Result{}, nil
	}

	// Observe the Lima instance on the host and branch on its state:
	//   - a failed operation: report it and requeue with backoff;
	//   - missing: create and start it;
	//   - present but not running: re-check later;
	//   - running: record its status and we are done.
	name := InstanceName(limamachine)
	st, err := r.LimaClient.GetStatus(ctx, name)
	if err != nil {
		return ctrl.Result{}, err
	}

	// An operation can fail at any point (start, stop, delete), regardless
	// of whether the instance exists. Report it in the status and return a
	// custom error so the request is requeued with backoff.
	if st.OperationFailed() {
		msg := st.OperationErrorMessage()
		limamachine.Status.FailureMessage = &msg
		log.Error(errors.New(msg), "Lima operation failed", "instance", name, "action", st.Operation.Action)
		return ctrl.Result{}, &OperationError{Action: st.Operation.Action, Message: msg}
	}

	instance, err := st.LimaInstance()
	if err != nil {
		return ctrl.Result{}, err
	}

	if instance == nil {
		// The instance does not exist yet: create and start it; a busy
		// agent is handled by requeueing.
		log.Info("Creating Lima instance", "instance", name)
		if err := r.LimaClient.Start(ctx, limactl.StartOptions{
			Name:      name,
			Image:     limamachine.Spec.Image,
			CPUs:      limamachine.Spec.Resources.CPUs,
			MemoryGiB: quantityToGiB(limamachine.Spec.Resources.Memory),
			DiskGiB:   quantityToGiB(limamachine.Spec.Resources.Disk),
			Args:      limamachine.Spec.Args,
		}); err != nil {
			if errors.Is(err, limactl.ErrBusy) {
				// Another operation (e.g. a delete) is still in flight; retry later.
				log.Info("Lima instance is busy, requeuing", "instance", name, "retryAfter", busyRetryDelay)
				return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
			}
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}

	if !instance.IsRunning() {
		// The instance exists but is not running: an operation may still be
		// settling, or the VM was stopped. Re-check later.
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}

	// The instance is running: record its provider ID and mark it ready.
	providerID := fmt.Sprintf("lima://%s", name)
	limamachine.Status.ProviderID = &providerID
	limamachine.Status.Ready = true
	limamachine.Status.FailureMessage = nil
	return ctrl.Result{}, nil
}

// OperationError reports a failed lima-agent operation on a Lima
// instance. Reconcile returns it so the request is requeued with
// exponential backoff.
type OperationError struct {
	// Action is the operation that failed (start, stop or delete).
	Action string
	// Message is the error reported by the host.
	Message string
}

func (e *OperationError) Error() string {
	return fmt.Sprintf("lima %s operation failed: %s", e.Action, e.Message)
}

// SetupWithManager registers the controller with the manager.
func (r *LimaMachineReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1beta1.LimaMachine{}).
		Complete(reconcile.AsReconciler(r.Client, r))
}

// InstanceName returns the Lima instance name for a LimaMachine. The
// name is namespaced to avoid collisions between clusters sharing one
// host and sanitized to what limactl and lima-agent accept.
func InstanceName(limamachine *infrav1beta1.LimaMachine) string {
	return limactl.SanitizeInstanceName(limamachine.Namespace, limamachine.Name)
}

var oneGiB = resource.MustParse("1Gi")

// quantityToGiB converts a resource.Quantity to GiB as accepted by
// "limactl start --memory/--disk". A nil quantity returns 0, meaning
// "use the template default".
func quantityToGiB(q *resource.Quantity) float32 {
	if q == nil {
		return 0
	}
	return float32(q.Value() / oneGiB.Value())
}

func isInstanceNotFound(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "does not exist") || strings.Contains(msg, "not found")
}
