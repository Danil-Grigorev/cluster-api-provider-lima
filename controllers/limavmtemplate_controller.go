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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/cluster-api/util/patch"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

// cacheNameSuffix is appended to the LimaVMTemplate name to derive the
// throwaway instance name used to pre-cache its base images.
const cacheNameSuffix = "-cache"

// LimaVMTemplateReconciler pre-caches the base images of LimaVMTemplate
// resources on the host so that machines referencing them start without
// downloading anything.
type LimaVMTemplateReconciler struct {
	// client.Client reads and writes Kubernetes objects for the reconciler.
	client.Client
	// Scheme resolves Go types to their GVKs for patches.
	Scheme *runtime.Scheme
	// Lima drives the host-side cache preparation.
	Lima *LimaClient
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limavmtemplates,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limavmtemplates/status,verbs=get;update;patch

// Reconcile prepares the template's base image cache on the host and keeps
// its Ready condition in sync.
func (r *LimaVMTemplateReconciler) Reconcile(ctx context.Context, limavmtemplate *infrav1alpha1.LimaVMTemplate) (ctrl.Result, error) {
	log := log.FromContext(ctx)

	helper, err := patch.NewHelper(limavmtemplate, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}

	defer func() {
		patchErr := helper.Patch(ctx, limavmtemplate, patch.WithOwnedConditions{
			Conditions: []string{infrav1alpha1.ReadyCondition},
		})
		if patchErr != nil {
			err = errors.Join(err, patchErr)
		}
	}()

	if !limavmtemplate.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	if conditions.IsTrue(limavmtemplate, infrav1alpha1.ReadyCondition) {
		return ctrl.Result{}, nil
	}

	name := cacheInstanceName(limavmtemplate)

	st, err := r.Lima.GetStatus(ctx, name)
	if err != nil {
		return ctrl.Result{}, err
	}

	switch {
	case st.OperationInProgress():
		setTemplateReadyCondition(limavmtemplate, infrav1alpha1.ReasonPreparing, fmt.Sprintf("cache preparation for Lima instance %q is in progress", name))
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	case st.OperationFailed():
		setTemplateReadyCondition(limavmtemplate, infrav1alpha1.ReasonTemplateOperationFailed, st.OperationErrorMessage())
		log.Info("Cache preparation failed, reissuing", "instance", name)
	case st.Operation != nil:
		setTemplateReadyCondition(limavmtemplate, infrav1alpha1.ReasonCached, "the base image cache is prepared on the host")
		return ctrl.Result{}, nil
	}

	templateYAML, err := marshalLimaTemplate(&limavmtemplate.Spec.Template, nil)
	if err != nil {
		return ctrl.Result{}, err
	}

	if err := r.Lima.Prepare(ctx, name, limactl.StartRequest{TemplateYAML: string(templateYAML)}); err != nil && !errors.Is(err, limactl.ErrBusy) {
		return ctrl.Result{}, err
	}

	setTemplateReadyCondition(limavmtemplate, infrav1alpha1.ReasonPreparing, fmt.Sprintf("preparing the base image cache for Lima instance %q", name))

	return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
}

// cacheInstanceName derives the throwaway instance name used to pre-cache
// the template's base images.
func cacheInstanceName(limavmtemplate *infrav1alpha1.LimaVMTemplate) string {
	return limactl.SanitizeInstanceName(limavmtemplate.Namespace, limavmtemplate.Name+cacheNameSuffix)
}

// setTemplateReadyCondition sets the Ready condition on the LimaVMTemplate.
func setTemplateReadyCondition(limavmtemplate *infrav1alpha1.LimaVMTemplate, reason, message string) {
	status := metav1.ConditionFalse
	if reason == infrav1alpha1.ReasonCached {
		status = metav1.ConditionTrue
	}

	conditions.Set(limavmtemplate, metav1.Condition{
		Type:    infrav1alpha1.ReadyCondition,
		Status:  status,
		Reason:  reason,
		Message: message,
	})
}

// SetupWithManager watches LimaVMTemplate objects.
func (r *LimaVMTemplateReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1alpha1.LimaVMTemplate{}).
		Complete(reconcile.AsReconciler(r.Client, r))
}
