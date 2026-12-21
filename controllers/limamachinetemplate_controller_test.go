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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

var _ = Describe("LimaMachineTemplateReconciler", func() {
	const (
		name      = "test-template"
		namespace = "default"
	)

	var (
		scheme *runtime.Scheme
		k8s    client.Client
		r      *LimaMachineTemplateReconciler
		lima   *fakeLimaClient
	)

	BeforeEach(func() {
		scheme = runtime.NewScheme()
		utilruntime.Must(clientgoscheme.AddToScheme(scheme))
		utilruntime.Must(infrav1alpha1.AddToScheme(scheme))

		k8s = fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(&infrav1alpha1.LimaMachineTemplate{}, &infrav1alpha1.LimaVMTemplate{}).
			Build()
		lima = &fakeLimaClient{}
		r = &LimaMachineTemplateReconciler{Client: k8s, Lima: NewLimaClient(lima)}
	})

	// machineTemplate builds a LimaMachineTemplate with the given resources and VM template ref.
	machineTemplate := func(resources infrav1alpha1.LimaMachineResources, templateRef *corev1.ObjectReference) *infrav1alpha1.LimaMachineTemplate {
		return &infrav1alpha1.LimaMachineTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec: infrav1alpha1.LimaMachineTemplateSpec{
				Template: infrav1alpha1.LimaMachineTemplateResource{
					Spec: infrav1alpha1.LimaMachineSpec{
						TemplateRef: templateRef,
						Resources:   resources,
					},
				},
			},
		}
	}

	// vmTemplate builds a LimaVMTemplate with the given guest architecture.
	vmTemplate := func(arch *string) *infrav1alpha1.LimaVMTemplate {
		return &infrav1alpha1.LimaVMTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: "test-vm", Namespace: namespace},
			Spec: infrav1alpha1.LimaVMTemplateSpec{
				Template: infrav1alpha1.LimaTemplate{Arch: arch},
			},
		}
	}

	It("derives the capacity and node info from the spec", func(ctx context.Context) {
		tmpl := machineTemplate(infrav1alpha1.LimaMachineResources{
			CPUs:   1,
			Memory: ptr.To(resource.MustParse("1Gi")),
		}, nil)
		Expect(k8s.Create(ctx, tmpl)).To(Succeed())

		res, err := r.Reconcile(ctx, tmpl)
		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(Equal(ctrl.Result{}))

		fetched := &infrav1alpha1.LimaMachineTemplate{}
		Expect(k8s.Get(ctx, client.ObjectKeyFromObject(tmpl), fetched)).To(Succeed())
		Expect(fetched.Status.Capacity.Cpu().Value()).To(BeNumerically("==", 1))
		Expect(fetched.Status.Capacity.Memory().Equal(resource.MustParse("1Gi"))).To(BeTrue())
		Expect(fetched.Status.NodeInfo.Architecture).To(Equal(infrav1alpha1.ArchitectureArm64))
		Expect(fetched.Status.NodeInfo.OperatingSystem).To(Equal("linux"))
	})

	It("maps the aarch64 guest architecture to arm64", func(ctx context.Context) {
		Expect(k8s.Create(ctx, vmTemplate(ptr.To("aarch64")))).To(Succeed())
		tmpl := machineTemplate(infrav1alpha1.LimaMachineResources{
			CPUs:   2,
			Memory: ptr.To(resource.MustParse("4Gi")),
		}, &corev1.ObjectReference{Name: "test-vm"})
		Expect(k8s.Create(ctx, tmpl)).To(Succeed())

		_, err := r.Reconcile(ctx, tmpl)
		Expect(err).NotTo(HaveOccurred())

		fetched := &infrav1alpha1.LimaMachineTemplate{}
		Expect(k8s.Get(ctx, client.ObjectKeyFromObject(tmpl), fetched)).To(Succeed())
		Expect(fetched.Status.NodeInfo.Architecture).To(Equal(infrav1alpha1.ArchitectureArm64))
	})

	It("maps the x86_64 guest architecture to amd64", func(ctx context.Context) {
		Expect(k8s.Create(ctx, vmTemplate(ptr.To("x86_64")))).To(Succeed())
		tmpl := machineTemplate(infrav1alpha1.LimaMachineResources{
			CPUs:   2,
			Memory: ptr.To(resource.MustParse("4Gi")),
		}, &corev1.ObjectReference{Name: "test-vm"})
		Expect(k8s.Create(ctx, tmpl)).To(Succeed())

		_, err := r.Reconcile(ctx, tmpl)
		Expect(err).NotTo(HaveOccurred())

		fetched := &infrav1alpha1.LimaMachineTemplate{}
		Expect(k8s.Get(ctx, client.ObjectKeyFromObject(tmpl), fetched)).To(Succeed())
		Expect(fetched.Status.NodeInfo.Architecture).To(Equal(infrav1alpha1.ArchitectureAmd64))
	})

	It("returns an error when the referenced VM template is missing", func(ctx context.Context) {
		tmpl := machineTemplate(infrav1alpha1.LimaMachineResources{
			CPUs:   2,
			Memory: ptr.To(resource.MustParse("4Gi")),
		}, &corev1.ObjectReference{Name: "missing-vm"})
		Expect(k8s.Create(ctx, tmpl)).To(Succeed())

		_, err := r.Reconcile(ctx, tmpl)
		Expect(err).To(HaveOccurred())
	})

	It("leaves the status untouched when it already matches the spec", func(ctx context.Context) {
		tmpl := machineTemplate(infrav1alpha1.LimaMachineResources{
			CPUs:   1,
			Memory: ptr.To(resource.MustParse("1Gi")),
		}, nil)
		tmpl.Status.Capacity = corev1.ResourceList{
			corev1.ResourceCPU:    *resource.NewQuantity(1, resource.DecimalSI),
			corev1.ResourceMemory: resource.MustParse("1Gi"),
		}
		tmpl.Status.NodeInfo = infrav1alpha1.NodeInfo{
			Architecture:    infrav1alpha1.ArchitectureArm64,
			OperatingSystem: "linux",
		}
		Expect(k8s.Create(ctx, tmpl)).To(Succeed())
		resourceVersion := tmpl.ResourceVersion

		_, err := r.Reconcile(ctx, tmpl)
		Expect(err).NotTo(HaveOccurred())

		fetched := &infrav1alpha1.LimaMachineTemplate{}
		Expect(k8s.Get(ctx, client.ObjectKeyFromObject(tmpl), fetched)).To(Succeed())
		Expect(fetched.ResourceVersion).To(Equal(resourceVersion))
	})

	It("falls back to the VM template resources when the machine resources are unset", func(ctx context.Context) {
		vmTmpl := vmTemplate(nil)
		vmTmpl.Spec.Template.CPUs = 8
		vmTmpl.Spec.Template.Memory = ptr.To(resource.MustParse("8Gi"))
		Expect(k8s.Create(ctx, vmTmpl)).To(Succeed())

		tmpl := machineTemplate(infrav1alpha1.LimaMachineResources{}, &corev1.ObjectReference{Name: "test-vm"})
		Expect(k8s.Create(ctx, tmpl)).To(Succeed())

		_, err := r.Reconcile(ctx, tmpl)
		Expect(err).NotTo(HaveOccurred())

		fetched := &infrav1alpha1.LimaMachineTemplate{}
		Expect(k8s.Get(ctx, client.ObjectKeyFromObject(tmpl), fetched)).To(Succeed())
		Expect(fetched.Status.Capacity.Cpu().Value()).To(BeNumerically("==", 8))
		Expect(fetched.Status.Capacity.Memory().Equal(resource.MustParse("8Gi"))).To(BeTrue())
	})

	It("falls back to the host defaults when no resource is set", func(ctx context.Context) {
		lima.hostDefaults = &limactl.HostDefaults{CPUs: 3, MemoryBytes: 2 * 1024 * 1024 * 1024, Arch: "amd64", OS: "darwin"}

		tmpl := machineTemplate(infrav1alpha1.LimaMachineResources{}, nil)
		Expect(k8s.Create(ctx, tmpl)).To(Succeed())

		_, err := r.Reconcile(ctx, tmpl)
		Expect(err).NotTo(HaveOccurred())

		fetched := &infrav1alpha1.LimaMachineTemplate{}
		Expect(k8s.Get(ctx, client.ObjectKeyFromObject(tmpl), fetched)).To(Succeed())
		Expect(fetched.Status.Capacity.Cpu().Value()).To(BeNumerically("==", 3))
		Expect(fetched.Status.Capacity.Memory().Equal(resource.MustParse("2Gi"))).To(BeTrue())
		Expect(fetched.Status.NodeInfo.Architecture).To(Equal(infrav1alpha1.ArchitectureAmd64))
		Expect(fetched.Status.NodeInfo.OperatingSystem).To(Equal("linux"))
	})
})
