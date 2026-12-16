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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/controllers/clustercache"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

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
	status        *limactl.InstanceStatus
	startErr      error
	startCalled   bool
	startReq      limactl.StartRequest
	prepareCalled bool
	prepareErr    error
	prepareReq    limactl.StartRequest
	deleteCalled  bool
	deleteErr     error
	restartCalled bool
	restartErr    error
	updateCalled  bool
	updateErr     error
	updateReq     limactl.StartRequest
	lbConfig      string
	hostDefaults  *limactl.HostDefaults
	hostErr       error
}

func (f *fakeLimaClient) GetStatus(context.Context, string) (*limactl.InstanceStatus, error) {
	st := limactl.InstanceStatus{}
	if f.status != nil {
		st = *f.status
	}

	if st.HostVMType == "" {
		st.HostVMType = limatype.QEMU
	}

	return &st, nil
}

func (f *fakeLimaClient) Start(_ context.Context, _ string, req limactl.StartRequest) error {
	f.startCalled = true
	f.startReq = req

	return f.startErr
}

func (f *fakeLimaClient) Prepare(_ context.Context, _ string, req limactl.StartRequest) error {
	f.prepareCalled = true
	f.prepareReq = req

	return f.prepareErr
}

func (f *fakeLimaClient) Delete(context.Context, string) error {
	f.deleteCalled = true
	return f.deleteErr
}

func (f *fakeLimaClient) Restart(_ context.Context, _ string) error {
	f.restartCalled = true
	return f.restartErr
}

func (f *fakeLimaClient) Update(_ context.Context, _ string, req limactl.StartRequest) error {
	f.updateCalled = true
	f.updateReq = req
	return f.updateErr
}

func (f *fakeLimaClient) WriteLBConfig(_ context.Context, _, config string) error {
	f.lbConfig = config
	return nil
}

func (f *fakeLimaClient) HostDefaults(context.Context) (*limactl.HostDefaults, error) {
	if f.hostErr != nil {
		return nil, f.hostErr
	}

	if f.hostDefaults != nil {
		return f.hostDefaults, nil
	}

	return &limactl.HostDefaults{CPUs: 4, MemoryBytes: 4 * 1024 * 1024 * 1024, Arch: "arm64", OS: "darwin"}, nil
}

var _ = Describe("LimaMachineReconciler", func() {
	const (
		instanceName = "default-test-machine"
		name         = "test-machine"
		namespace    = "default"

		// testBootstrapData is a minimal CAPI KubeadmConfig cloud-config
		// document, as produced by the kubeadm bootstrap provider.
		testBootstrapData = `## template: jinja
#cloud-config
write_files:
-   path: /run/kubeadm/kubeadm.yaml
    owner: root:root
    permissions: '0640'
    content: |
      ---
      kind: InitConfiguration
runcmd:
  - "kubeadm init --config /run/kubeadm/kubeadm.yaml -v 5 && echo success > /run/cluster-api/bootstrap-success.complete"
`
	)

	var (
		scheme         *runtime.Scheme
		lima           *fakeLimaClient
		r              *LimaMachineReconciler
		cluster        *clusterv1.Cluster
		ownerMachine   *clusterv1.Machine
		machine        *infrav1alpha1.LimaMachine
		workloadClient client.Client
	)

	BeforeEach(func() {
		scheme = runtime.NewScheme()
		utilruntime.Must(clientgoscheme.AddToScheme(scheme))
		utilruntime.Must(clusterv1.AddToScheme(scheme))
		utilruntime.Must(infrav1alpha1.AddToScheme(scheme))

		// The reconciler fetches the Cluster the owner Machine belongs
		// to; simulate both the cluster and its name label on the owner
		// Machine so reconciliation proceeds.
		cluster = &clusterv1.Cluster{}
		cluster.Name = "test-cluster"
		cluster.Namespace = namespace
		cluster.Spec.InfrastructureRef = clusterv1.ContractVersionedObjectReference{
			Kind:     "LimaCluster",
			Name:     cluster.Name,
			APIGroup: infrav1alpha1.GroupVersion.Group,
		}

		ownerMachine = &clusterv1.Machine{}
		ownerMachine.Name = name
		ownerMachine.Namespace = namespace
		ownerMachine.UID = "11111111-1111-1111-1111-111111111111"
		ownerMachine.Labels = map[string]string{clusterv1.ClusterNameLabel: cluster.Name}
		// The reconciler waits for bootstrap data; simulate it being set
		// so reconciliation proceeds past that gate.
		ownerMachine.Spec.Bootstrap.DataSecretName = ptr.To("test-bootstrap")

		machine = &infrav1alpha1.LimaMachine{}
		machine.Name = name
		machine.Namespace = namespace
		machine.OwnerReferences = []metav1.OwnerReference{
			{
				APIVersion: clusterv1.GroupVersion.String(),
				Kind:       "Machine",
				Name:       ownerMachine.Name,
				UID:        ownerMachine.UID,
			},
		}
		controllerutil.AddFinalizer(machine, MachineFinalizer)

		lima = &fakeLimaClient{}
		// The reconciler reads the bootstrap data secret when creating the
		// instance; simulate it with a minimal secret carrying a CAPI
		// cloud-config bootstrap document under the "value" key.
		bootstrapSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: *ownerMachine.Spec.Bootstrap.DataSecretName, Namespace: namespace},
			Data:       map[string][]byte{"value": []byte(testBootstrapData)},
		}

		k8s := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(cluster, ownerMachine, machine, bootstrapSecret).
			WithStatusSubresource(machine, &infrav1alpha1.LimaVMTemplate{}).
			Build()
		// The reconciler stamps providerID on the workload cluster Node;
		// simulate the workload API server with a node under the name
		// kubelet registers it with (the Lima guest hostname).
		workloadClient = fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: nodeName(machine)}}).
			Build()
		r = &LimaMachineReconciler{
			Client:       k8s,
			Scheme:       scheme,
			Lima:         NewLimaClient(lima),
			ClusterCache: clustercache.NewFakeClusterCache(workloadClient, client.ObjectKeyFromObject(cluster)),
		}
	})

	// setControlPlaneInitialized simulates the workload cluster control plane
	// being initialized so the Node stamping path runs.
	setControlPlaneInitialized := func(ctx context.Context) {
		conditions.Set(cluster, metav1.Condition{
			Type:               clusterv1.ClusterControlPlaneInitializedCondition,
			Status:             metav1.ConditionTrue,
			Reason:             clusterv1.ClusterControlPlaneInitializedReason,
			Message:            "Test setup: control plane initialized",
			LastTransitionTime: metav1.Now(),
		})
		Expect(r.Client.Update(ctx, cluster)).To(Succeed())
	}

	// The instance reports "Running" as soon as the VM process has
	// started, while the agent's start operation may still be in
	// flight. A running instance is authoritative, so Ready is claimed
	// without waiting for the operation to settle.
	It("marks ready while a start operation is still in flight once the instance reports running", func(ctx context.Context) {
		setControlPlaneInitialized(ctx)

		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{
				Name:     instanceName,
				Hostname: "lima-" + instanceName,
				Status:   limatype.StatusRunning,
				Config:   &limatype.LimaYAML{Networks: []limatype.Network{{Lima: userV2NetworkName}}},
			},
			NetworkIPs: map[string]string{userV2NetworkName: "192.168.105.2"},
			Operation:  &limactl.Operation{Action: "start", State: limactl.OperationRunning},
		}

		res, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeZero())
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeTrue(),
			"reason: %s", conditions.GetReason(machine, infrav1alpha1.ReadyCondition))
		Expect(machine.Status.Initialization.Provisioned).NotTo(BeNil())
		Expect(*machine.Status.Initialization.Provisioned).To(BeTrue())
		Expect(machine.Spec.ProviderID).To(Equal("lima://" + instanceName))
	})

	It("requeues while a start operation is in flight and the instance is not running", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{
			Instance:  &limatype.Instance{Name: instanceName, Status: limatype.StatusStopped},
			Operation: &limactl.Operation{Action: "start", State: limactl.OperationRunning},
		}

		res, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(busyRetryDelay))
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeFalse())
		Expect(machine.Status.Initialization.Provisioned).To(BeNil())
		Expect(machine.Spec.ProviderID).To(BeEmpty())
	})

	It("marks ready once the start operation succeeded and the instance is running", func(ctx context.Context) {
		// The reconciler stamps the workload Node only after the control plane is
		// initialized; simulate the condition so the stamping path runs.
		setControlPlaneInitialized(ctx)

		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{
				Name:     instanceName,
				Hostname: "lima-" + instanceName,
				Status:   limatype.StatusRunning,
				Config:   &limatype.LimaYAML{Networks: []limatype.Network{{Lima: userV2NetworkName}}},
			},
			Operation: &limactl.Operation{
				Action: "start", State: limactl.OperationSucceeded,
			},
			NetworkIPs: map[string]string{userV2NetworkName: "192.168.105.2"},
		}

		res, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeZero())
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeTrue(),
			"reason: %s", conditions.GetReason(machine, infrav1alpha1.ReadyCondition))
		Expect(machine.Status.Initialization.Provisioned).NotTo(BeNil())
		Expect(*machine.Status.Initialization.Provisioned).To(BeTrue())
		Expect(machine.Spec.ProviderID).NotTo(BeEmpty())
		Expect(machine.Spec.ProviderID).To(Equal("lima://" + instanceName))
		Expect(machine.Status.Addresses).To(Equal([]clusterv1.MachineAddress{
			{Type: clusterv1.MachineInternalIP, Address: "192.168.105.2"},
			{Type: clusterv1.MachineInternalDNS, Address: "lima-" + instanceName + ".internal"},
		}))

		// The workload cluster Node is stamped with the same providerID.
		workloadNode := &corev1.Node{}
		Expect(workloadClient.Get(ctx, client.ObjectKey{Name: nodeName(machine)}, workloadNode)).To(Succeed())
		Expect(workloadNode.Spec.ProviderID).To(Equal(machine.Spec.ProviderID))
	})

	It("switches a shared-network instance onto user-v2", func(ctx context.Context) {
		setControlPlaneInitialized(ctx)

		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{
				Name:   instanceName,
				Status: limatype.StatusRunning,
				Config: &limatype.LimaYAML{Networks: []limatype.Network{{Lima: limactl.SharedNetworkName}}},
			},
			NetworkIPs: map[string]string{"shared": "192.168.105.2"},
		}

		res, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(busyRetryDelay))
		Expect(lima.updateCalled).To(BeTrue())
		Expect(lima.updateReq.Networks).To(Equal([]limatype.Network{{Lima: userV2NetworkName}}))
		Expect(lima.restartCalled).To(BeFalse())
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeFalse())
		Expect(conditions.IsTrue(machine, infrav1alpha1.NetworkReadyCondition)).To(BeFalse())
		Expect(conditions.GetReason(machine, infrav1alpha1.NetworkReadyCondition)).To(Equal(infrav1alpha1.ReasonSwitchingNetwork))
	})

	It("restarts an instance whose config is user-v2 but which still rides another network", func(ctx context.Context) {
		setControlPlaneInitialized(ctx)

		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{
				Name:   instanceName,
				Status: limatype.StatusRunning,
				Config: &limatype.LimaYAML{Networks: []limatype.Network{{Lima: userV2NetworkName}}},
			},
			NetworkIPs: map[string]string{limactl.SharedNetworkName: "192.168.105.2"},
		}

		res, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(busyRetryDelay))
		Expect(lima.updateCalled).To(BeFalse())
		Expect(lima.restartCalled).To(BeTrue())
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeFalse())
		Expect(conditions.IsTrue(machine, infrav1alpha1.NetworkReadyCondition)).To(BeFalse())
	})

	It("requeues when the user-v2 switch hits a busy instance", func(ctx context.Context) {
		setControlPlaneInitialized(ctx)

		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{
				Name:   instanceName,
				Status: limatype.StatusRunning,
				Config: &limatype.LimaYAML{Networks: []limatype.Network{{Lima: limactl.SharedNetworkName}}},
			},
			NetworkIPs: map[string]string{"shared": "192.168.105.2"},
		}
		lima.updateErr = limactl.ErrBusy

		res, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(busyRetryDelay))
		Expect(lima.updateCalled).To(BeTrue())
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeFalse())
	})

	It("does not restart an instance whose user-v2 network carries filled defaults", func(ctx context.Context) {
		setControlPlaneInitialized(ctx)

		// Lima fills each network with a MAC address, interface name and
		// metric when loading the config; the switch condition must ignore
		// those and match on the network name alone.
		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{
				Name:   instanceName,
				Status: limatype.StatusRunning,
				Config: &limatype.LimaYAML{Networks: []limatype.Network{{
					Lima:       userV2NetworkName,
					MACAddress: "5e:5c:40:d3:2f:01",
					Interface:  "lima0",
					Metric:     ptr.To(uint32(100)),
				}}},
			},
			NetworkIPs: map[string]string{userV2NetworkName: "192.168.105.2"},
		}

		_, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(lima.updateCalled).To(BeFalse())
		Expect(lima.restartCalled).To(BeFalse())
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeTrue())
		Expect(conditions.IsTrue(machine, infrav1alpha1.NetworkReadyCondition)).To(BeTrue())
	})
	It("does not mark ready and requeues while the running instance holds no network address yet", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{Name: instanceName, Status: limatype.StatusRunning},
		}

		res, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(busyRetryDelay))
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeFalse(),
			"reason: %s", conditions.GetReason(machine, infrav1alpha1.ReadyCondition))
		Expect(conditions.GetReason(machine, infrav1alpha1.ReadyCondition)).To(Equal(infrav1alpha1.ReasonWaitingForAddresses))
		Expect(machine.Status.Addresses).To(BeEmpty())
	})

	It("marks ready when no operation was ever issued and the instance is running", func(ctx context.Context) {
		setControlPlaneInitialized(ctx)

		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{
				Name:   instanceName,
				Status: limatype.StatusRunning,
				Config: &limatype.LimaYAML{Networks: []limatype.Network{{Lima: userV2NetworkName}}},
			},
			NetworkIPs: map[string]string{userV2NetworkName: "192.168.105.2"},
		}

		_, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeTrue())
		Expect(conditions.IsTrue(machine, infrav1alpha1.NetworkReadyCondition)).To(BeTrue())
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
		// The bootstrap cloud-config is handed off verbatim via the seedfrom provisions.
		Expect(lima.startReq.Provision).To(HaveLen(3))
		Expect(lima.startReq.Provision[0].Mode).To(Equal("data"))
		Expect(lima.startReq.Provision[0].Path).To(Equal("/etc/lima-cai/user-cloud-config.yaml"))
		Expect(lima.startReq.Provision[0].Content).To(Equal(testBootstrapData))
		Expect(lima.startReq.Provision[1].Mode).To(Equal("data"))
		Expect(lima.startReq.Provision[1].Path).To(Equal("/usr/local/sbin/lima-cai-apply-cloud-config"))
		Expect(lima.startReq.Provision[2].Mode).To(Equal("system"))
		Expect(lima.startReq.Provision[2].Script).To(ContainSubstring("LIMA_REBOOT_REQUIRED"))
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeFalse())
		Expect(conditions.GetReason(machine, infrav1alpha1.ReadyCondition)).To(Equal(infrav1alpha1.ReasonCreating))
	})

	It("requeues on busy without failing the reconcile", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{}
		lima.startErr = limactl.ErrBusy

		res, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(busyRetryDelay))
		Expect(machine.Status.Initialization.Provisioned).To(BeNil())
	})

	It("resolves a declarative template with containerd and probes", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{}
		vmTemplate := &infrav1alpha1.LimaVMTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: "test-template", Namespace: namespace},
			Spec: infrav1alpha1.LimaVMTemplateSpec{
				Template: infrav1alpha1.LimaTemplate{
					Base: []string{"template:_images/ubuntu-lts"},
					Containerd: &infrav1alpha1.LimaContainerd{
						System: ptr.To(true),
						User:   ptr.To(false),
					},
					Probes: []infrav1alpha1.LimaProbe{
						{Description: "kubeadm to be installed", Script: ptr.To("command -v kubeadm")},
					},
				},
			},
		}
		Expect(r.Client.Create(ctx, vmTemplate)).To(Succeed())
		conditions.Set(vmTemplate, metav1.Condition{
			Type:    infrav1alpha1.ReadyCondition,
			Status:  metav1.ConditionTrue,
			Reason:  infrav1alpha1.ReasonCached,
			Message: "cached",
		})
		Expect(r.Client.Status().Update(ctx, vmTemplate)).To(Succeed())
		machine.Spec.TemplateRef = &corev1.ObjectReference{
			APIVersion: infrav1alpha1.GroupVersion.String(),
			Kind:       "LimaVMTemplate",
			Name:       vmTemplate.Name,
		}

		res, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(busyRetryDelay))
		Expect(lima.startCalled).To(BeTrue())
		Expect(lima.startReq.TemplateYAML).To(ContainSubstring("base:"))
		Expect(lima.startReq.TemplateYAML).To(ContainSubstring("template:_images/ubuntu-lts"))
		Expect(lima.startReq.TemplateYAML).To(ContainSubstring("containerd:"))
		Expect(lima.startReq.TemplateYAML).To(ContainSubstring("system: true"))
		Expect(lima.startReq.TemplateYAML).To(ContainSubstring("user: false"))
		Expect(lima.startReq.TemplateYAML).To(ContainSubstring("probes:"))
		Expect(lima.startReq.TemplateYAML).To(ContainSubstring("kubeadm to be installed"))
	})

	It("fails with OperationFailed when the referenced LimaVMTemplate is missing", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{}
		machine.Spec.TemplateRef = &corev1.ObjectReference{
			APIVersion: infrav1alpha1.GroupVersion.String(),
			Kind:       "LimaVMTemplate",
			Name:       "missing-template",
		}

		_, err := r.Reconcile(ctx, machine)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("LimaVMTemplate default/missing-template not found"))
		Expect(conditions.IsTrue(machine, infrav1alpha1.ReadyCondition)).To(BeFalse())
		Expect(conditions.GetReason(machine, infrav1alpha1.ReadyCondition)).To(Equal(infrav1alpha1.ReasonOperationFailed))
		Expect(lima.startCalled).To(BeFalse())
	})

	It("drops the finalizer when the instance is already gone", func(ctx context.Context) {
		lima.deleteErr = limactl.ErrNotFound
		lima.status = &limactl.InstanceStatus{}
		machine.DeletionTimestamp = ptr.To(metav1.NewTime(time.Now()))

		_, err := r.Reconcile(ctx, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(lima.deleteCalled).To(BeTrue())
		Expect(controllerutil.ContainsFinalizer(machine, MachineFinalizer)).To(BeFalse())
	})
})

var _ = Describe("networksFor", func() {
	It("attaches user-v2 for vz machines", func() {
		networks, err := networksFor(ptr.To(limatype.VZ), limatype.QEMU)
		Expect(err).NotTo(HaveOccurred())
		Expect(networks).To(Equal([]limatype.Network{
			{Lima: userV2NetworkName},
		}))
	})

	It("attaches the shared managed network for machines that do not run vz", func() {
		networks, err := networksFor(ptr.To(limatype.QEMU), limatype.QEMU)
		Expect(err).NotTo(HaveOccurred())
		Expect(networks).To(Equal([]limatype.Network{
			{Lima: limactl.SharedNetworkName},
		}))
	})

	It("resolves an unset vmType against the host", func() {
		networks, err := networksFor(nil, "vz")
		Expect(err).NotTo(HaveOccurred())
		Expect(networks).To(Equal([]limatype.Network{
			{Lima: userV2NetworkName},
		}))
	})

	It("rejects a driver that Lima does not know", func() {
		_, err := networksFor(ptr.To("nonexistent"), "")
		Expect(err).To(HaveOccurred())
	})
})
