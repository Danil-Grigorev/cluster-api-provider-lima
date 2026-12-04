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
	"strings"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	infrav1beta1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1beta1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

// MachineFinalizer allows the provider to clean up the Lima instance
// before removing the LimaMachine from the cluster.
const MachineFinalizer = "limamachine.infrastructure.x-k8s.io"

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
func (r *LimaMachineReconciler) Reconcile(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	log := log.FromContext(ctx)

	limamachine := &infrav1beta1.LimaMachine{}
	if err := r.Get(ctx, req.NamespacedName, limamachine); err != nil {
		if errors.IsNotFound(err) {
			// Request object not found, could have been deleted after
			// reconcile request. Owned resources will be garbage
			// collected once they are next seen by the controller.
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// Handle deletion.
	if !limamachine.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(limamachine, MachineFinalizer) {
			log.Info("Deleting Lima instance", "instance", InstanceName(limamachine))
			if err := r.LimaClient.Delete(ctx, InstanceName(limamachine), false); err != nil {
				// limactl delete is idempotent; treat a missing instance as success.
				if !isInstanceNotFound(err) {
					return ctrl.Result{}, err
				}
			}
			controllerutil.RemoveFinalizer(limamachine, MachineFinalizer)
			if err := r.Update(ctx, limamachine); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	// Add the finalizer if it does not exist.
	if !controllerutil.ContainsFinalizer(limamachine, MachineFinalizer) {
		controllerutil.AddFinalizer(limamachine, MachineFinalizer)
		if err := r.Update(ctx, limamachine); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	// Provision the Lima instance if it does not exist yet.
	if limamachine.Status.ProviderID == nil {
		name := InstanceName(limamachine)
		log.Info("Creating Lima instance", "instance", name)
		instance, err := r.LimaClient.Start(ctx, limactl.StartOptions{
			Name:      name,
			Image:     limamachine.Spec.Image,
			CPUs:      limamachine.Spec.Resources.CPUs,
			MemoryGiB: quantityToGiB(limamachine.Spec.Resources.Memory),
			DiskGiB:   quantityToGiB(limamachine.Spec.Resources.Disk),
			Args:      limamachine.Spec.Args,
		})
		if err != nil {
			return ctrl.Result{}, err
		}
		providerID := fmt.Sprintf("lima://%s", instance.Name)
		limamachine.Status.ProviderID = &providerID
		limamachine.Status.Ready = instance.IsRunning()
		if err := r.Status().Update(ctx, limamachine); err != nil {
			return ctrl.Result{}, err
		}
	}

	return ctrl.Result{}, nil
}

// SetupWithManager registers the controller with the manager.
func (r *LimaMachineReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1beta1.LimaMachine{}).
		Complete(r)
}

// InstanceName returns the Lima instance name for a LimaMachine. The
// name is namespaced to avoid collisions between clusters and is
// sanitized to what limactl accepts.
func InstanceName(limamachine *infrav1beta1.LimaMachine) string {
	name := fmt.Sprintf("%s-%s", limamachine.Namespace, limamachine.Name)
	var builder strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.':
			builder.WriteRune(r)
		default:
			builder.WriteRune('-')
		}
	}
	return builder.String()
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
