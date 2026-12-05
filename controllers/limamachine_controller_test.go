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
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/cluster-api/util/conditions"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
	"github.com/lima-vm/lima/v2/pkg/limatype"
)

func TestControllers(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "controllers suite")
}

// fakeLimaClient is a scripted limactl.Client.
type fakeLimaClient struct {
	status       *limactl.InstanceStatus
	startErr     error
	startCalled  bool
	deleteCalled bool
}

func (f *fakeLimaClient) GetStatus(context.Context, string) (*limactl.InstanceStatus, error) {
	return f.status, nil
}

func (f *fakeLimaClient) Start(context.Context, string, limactl.StartRequest) error {
	f.startCalled = true
	return f.startErr
}

func (f *fakeLimaClient) Delete(context.Context, string) error {
	f.deleteCalled = true
	return nil
}

var _ = Describe("LimaMachineReconciler", func() {
	const (
		instanceName = "default-test-machine"
		name         = "test-machine"
		namespace    = "default"
	)

	var (
		scheme  *runtime.Scheme
		lima    *fakeLimaClient
		r       *LimaMachineReconciler
		machine *infrav1alpha1.LimaMachine
	)

	BeforeEach(func() {
		scheme = runtime.NewScheme()
		utilruntime.Must(clientgoscheme.AddToScheme(scheme))
		utilruntime.Must(infrav1alpha1.AddToScheme(scheme))

		machine = &infrav1alpha1.LimaMachine{}
		machine.Name = name
		machine.Namespace = namespace
		controllerutil.AddFinalizer(machine, MachineFinalizer)

		lima = &fakeLimaClient{}
		k8s := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(machine).
			WithStatusSubresource(machine).
			Build()
		r = &LimaMachineReconciler{Client: k8s, Scheme: scheme, LimaClient: lima}
	})

	// The instance reports "Running" as soon as the VM process has
	// started, while the agent's start operation (boot and
	// provisioning) may still be in flight. Ready must not be claimed
	// until the operation settles.
	It("does not mark ready while a start operation is in flight, even if the instance reports running", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{
			Instance:  &limatype.Instance{Name: instanceName, Status: limatype.StatusRunning},
			Operation: &limactl.Operation{Action: "start", State: limactl.OperationRunning},
		}

		res, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(busyRetryDelay))
		Expect(conditions.Get(machine, infrav1alpha1.ReadyCondition)).NotTo(BeNil())
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeFalse())
		Expect(machine.Status.Ready).To(BeFalse())
		Expect(machine.Status.ProviderID).To(BeNil())
	})

	It("marks ready once the start operation succeeded and the instance is running", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{Name: instanceName, Status: limatype.StatusRunning},
			Operation: &limactl.Operation{
				Action: "start", State: limactl.OperationSucceeded,
			},
		}

		res, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeZero())
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeTrue(),
			"reason: %s", conditions.GetReason(machine, infrav1alpha1.ReadyCondition))
		Expect(machine.Status.Ready).To(BeTrue())
		Expect(machine.Status.ProviderID).NotTo(BeNil())
		Expect(*machine.Status.ProviderID).To(Equal("lima://" + instanceName))
	})

	It("marks ready when no operation was ever issued and the instance is running", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{Name: instanceName, Status: limatype.StatusRunning},
		}

		_, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeTrue())
	})

	It("does not mark ready when the instance exists but is not running", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{Name: instanceName, Status: limatype.StatusStopped},
		}

		res, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(busyRetryDelay))
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeFalse())
		Expect(conditions.GetReason(machine, infrav1alpha1.ReadyCondition)).To(Equal(infrav1alpha1.ReasonNotRunning))
	})

	It("starts a missing instance and requeues without claiming ready", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{}

		res, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(busyRetryDelay))
		Expect(lima.startCalled).To(BeTrue())
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeFalse())
		Expect(conditions.GetReason(machine, infrav1alpha1.ReadyCondition)).To(Equal(infrav1alpha1.ReasonCreating))
	})

	It("requeues on busy without failing the reconcile", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{}
		lima.startErr = limactl.ErrBusy

		res, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(busyRetryDelay))
		Expect(machine.Status.Ready).To(BeFalse())
	})
})
