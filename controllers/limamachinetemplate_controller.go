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
	"runtime"

	"github.com/pbnjay/memory"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/cluster-api/util/patch"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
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
	helper, err := patch.NewHelper(limamachinetemplate, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}

	defer func() {
		if patchErr := helper.Patch(ctx, limamachinetemplate); patchErr != nil {
			err = errors.Join(err, patchErr)
		}
	}()

	vmTemplate := r.vmTemplateFor(ctx, limamachinetemplate)
	limamachinetemplate.Status.Capacity = templateCapacity(limamachinetemplate, vmTemplate)
	limamachinetemplate.Status.NodeInfo = templateNodeInfo(vmTemplate)

	return ctrl.Result{}, nil
}

// templateCapacity computes the resource capacity of machines created from
// the template: machine resources, then the VM template, then Lima defaults.
func templateCapacity(limamachinetemplate *infrav1alpha1.LimaMachineTemplate, vmTemplate *infrav1alpha1.LimaVMTemplate) corev1.ResourceList {
	resources := limamachinetemplate.Spec.Template.Spec.Resources

	cpus := int64(resources.CPUs)
	if cpus <= 0 {
		cpus = vmTemplateCPUs(vmTemplate)
	}

	capacity := corev1.ResourceList{
		corev1.ResourceCPU: *resource.NewQuantity(cpus, resource.DecimalSI),
	}

	mem := resources.Memory
	if mem == nil {
		mem = vmTemplateMemory(vmTemplate)
	}

	capacity[corev1.ResourceMemory] = *mem

	return capacity
}

// templateNodeInfo resolves the node info of machines created from the
// template: the architecture comes from the referenced LimaVMTemplate,
// defaulting to the host architecture like Lima does.
func templateNodeInfo(vmTemplate *infrav1alpha1.LimaVMTemplate) infrav1alpha1.NodeInfo {
	arch := hostArch()

	if vmTemplate != nil && vmTemplate.Spec.Template.Arch != nil {
		if *vmTemplate.Spec.Template.Arch == "aarch64" {
			arch = infrav1alpha1.ArchitectureArm64
		} else {
			arch = infrav1alpha1.ArchitectureAmd64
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

// vmTemplateCPUs returns the CPU count from the VM template, or the Lima
// built-in default when unset.
func vmTemplateCPUs(vmTemplate *infrav1alpha1.LimaVMTemplate) int64 {
	if vmTemplate != nil && vmTemplate.Spec.Template.CPUs != nil {
		return int64(*vmTemplate.Spec.Template.CPUs)
	}

	return defaultCPUs()
}

// vmTemplateMemory returns the memory from the VM template, or the Lima
// built-in default when unset.
func vmTemplateMemory(vmTemplate *infrav1alpha1.LimaVMTemplate) *resource.Quantity {
	if vmTemplate != nil && vmTemplate.Spec.Template.Memory != nil {
		return vmTemplate.Spec.Template.Memory
	}

	const limit = 4 * 1024 * 1024 * 1024

	half := int64(memory.TotalMemory()) / 2
	if half > limit {
		half = limit
	}

	return resource.NewQuantity(half, resource.BinarySI)
}

// defaultCPUs mirrors Lima's built-in CPU default: min(host CPUs, 4).
func defaultCPUs() int64 {
	const limit = 4
	if host := int64(runtime.NumCPU()); host < limit {
		return host
	}

	return limit
}

// hostArch maps the host architecture to a provider architecture, mirroring
// Lima's ResolveArch for unset values.
func hostArch() infrav1alpha1.Architecture {
	if runtime.GOARCH == "arm64" {
		return infrav1alpha1.ArchitectureArm64
	}

	return infrav1alpha1.ArchitectureAmd64
}

// SetupWithManager watches LimaMachineTemplate objects.
func (r *LimaMachineTemplateReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1alpha1.LimaMachineTemplate{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(reconcile.AsReconciler(r.Client, r))
}
