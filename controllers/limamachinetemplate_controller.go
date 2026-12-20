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

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
)

// nodeOperatingSystem is the operating system reported on LimaMachineTemplate status.
const nodeOperatingSystem = "linux"

// LimaMachineTemplateReconciler derives the capacity and node info of
// LimaMachineTemplate resources so the cluster autoscaler can scale machine
// deployments from zero and place pods on the right node type.
type LimaMachineTemplateReconciler struct {
	// client.Client reads and writes Kubernetes objects for the reconciler.
	client.Client
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limamachinetemplates,verbs=get;list;watch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limamachinetemplates/status,verbs=get;patch;update

// Reconcile keeps the capacity and node info status of the template in sync
// with its spec.
func (r *LimaMachineTemplateReconciler) Reconcile(ctx context.Context, limamachinetemplate *infrav1alpha1.LimaMachineTemplate) (ctrl.Result, error) {
	capacity := templateCapacity(limamachinetemplate)
	nodeInfo := r.templateNodeInfo(ctx, limamachinetemplate)

	if capacitiesEqual(limamachinetemplate.Status.Capacity, capacity) &&
		limamachinetemplate.Status.NodeInfo == nodeInfo {
		return ctrl.Result{}, nil
	}

	patch := client.MergeFrom(limamachinetemplate.DeepCopy())
	limamachinetemplate.Status.Capacity = capacity
	limamachinetemplate.Status.NodeInfo = nodeInfo

	if err := r.Status().Patch(ctx, limamachinetemplate, patch); err != nil {
		return ctrl.Result{}, err
	}

	return ctrl.Result{}, nil
}

// templateCapacity computes the resource capacity of machines created from
// the template.
func templateCapacity(limamachinetemplate *infrav1alpha1.LimaMachineTemplate) corev1.ResourceList {
	resources := limamachinetemplate.Spec.Template.Spec.Resources
	capacity := corev1.ResourceList{
		corev1.ResourceCPU: *resource.NewQuantity(int64(resources.CPUs), resource.DecimalSI),
	}

	if resources.Memory != nil {
		capacity[corev1.ResourceMemory] = *resources.Memory
	}

	return capacity
}

// templateNodeInfo resolves the node info of machines created from the
// template: the architecture comes from the referenced LimaVMTemplate,
// defaulting to amd64.
func (r *LimaMachineTemplateReconciler) templateNodeInfo(ctx context.Context, limamachinetemplate *infrav1alpha1.LimaMachineTemplate) infrav1alpha1.NodeInfo {
	arch := infrav1alpha1.ArchitectureAmd64

	if vmTemplate := r.vmTemplateFor(ctx, limamachinetemplate); vmTemplate != nil && vmTemplate.Spec.Template.Arch != nil {
		if *vmTemplate.Spec.Template.Arch == "aarch64" {
			arch = infrav1alpha1.ArchitectureArm64
		}
	}

	return infrav1alpha1.NodeInfo{
		Architecture:    arch,
		OperatingSystem: nodeOperatingSystem,
	}
}

// vmTemplateFor returns the LimaVMTemplate referenced by the template, or
// nil when there is no reference or the reference cannot be resolved.
func (r *LimaMachineTemplateReconciler) vmTemplateFor(ctx context.Context, limamachinetemplate *infrav1alpha1.LimaMachineTemplate) *infrav1alpha1.LimaVMTemplate {
	ref := limamachinetemplate.Spec.Template.Spec.TemplateRef
	if ref == nil {
		return nil
	}

	vmTemplate := &infrav1alpha1.LimaVMTemplate{}
	key := client.ObjectKey{Namespace: limamachinetemplate.Namespace, Name: ref.Name}

	if err := r.Get(ctx, key, vmTemplate); err != nil {
		return nil
	}

	return vmTemplate
}

// capacitiesEqual reports whether two resource capacity lists hold equal
// quantities.
func capacitiesEqual(a, b corev1.ResourceList) bool {
	if len(a) != len(b) {
		return false
	}

	for name, quantity := range a {
		other, ok := b[name]
		if !ok || !quantity.Equal(other) {
			return false
		}
	}

	return true
}

// SetupWithManager watches LimaMachineTemplate objects.
func (r *LimaMachineTemplateReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1alpha1.LimaMachineTemplate{}).
		Complete(reconcile.AsReconciler(r.Client, r))
}
