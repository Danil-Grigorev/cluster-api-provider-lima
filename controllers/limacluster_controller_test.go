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
	"strings"
	"time"

	"github.com/lima-vm/lima/v2/pkg/driverutil"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

var _ = Describe("LimaClusterReconciler", func() {
	const (
		name      = "test-cluster"
		namespace = "default"

		// lbInstanceName is the load balancer instance name the
		// reconciler derives from the LimaCluster.
		lbInstanceName = "default-test-cluster-lb"
	)

	var (
		scheme      *runtime.Scheme
		lima        *fakeLimaClient
		r           *LimaClusterReconciler
		cluster     *clusterv1.Cluster
		limacluster *infrav1alpha1.LimaCluster
	)

	BeforeEach(func() {
		scheme = runtime.NewScheme()
		utilruntime.Must(clientgoscheme.AddToScheme(scheme))
		utilruntime.Must(clusterv1.AddToScheme(scheme))
		utilruntime.Must(infrav1alpha1.AddToScheme(scheme))

		cluster = &clusterv1.Cluster{}
		cluster.Name = name
		cluster.Namespace = namespace
		cluster.Spec.InfrastructureRef = clusterv1.ContractVersionedObjectReference{
			Kind:     "LimaCluster",
			Name:     name,
			APIGroup: infrav1alpha1.GroupVersion.Group,
		}

		limacluster = &infrav1alpha1.LimaCluster{}
		limacluster.Name = name
		limacluster.Namespace = namespace
		limacluster.Labels = map[string]string{clusterv1.ClusterNameLabel: cluster.Name}
		limacluster.OwnerReferences = []metav1.OwnerReference{
			{
				APIVersion: clusterv1.GroupVersion.String(),
				Kind:       "Cluster",
				Name:       cluster.Name,
				UID:        "22222222-2222-2222-2222-222222222222",
			},
		}
		controllerutil.AddFinalizer(limacluster, ClusterFinalizer)

		k8s := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(cluster, limacluster).
			WithStatusSubresource(limacluster, &infrav1alpha1.LimaMachine{}).
			Build()
		lima = &fakeLimaClient{hostGOOS: "darwin"}
		r = &LimaClusterReconciler{Client: k8s, Scheme: scheme, Lima: NewLimaClient(lima)}
	})

	It("creates the load balancer instance with the host-access network", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{}

		res, err := r.Reconcile(ctx, limacluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(busyRetryDelay))
		Expect(lima.startCalled).To(BeTrue())
		Expect(lima.startReq.TemplateYAML).To(ContainSubstring("template:_images/ubuntu-lts"))
		Expect(lima.startReq.Flavor).To(Equal(limactl.FlavorLB))
		Expect(lima.startReq.Disk).To(Equal(float32(5)))
		Expect(lima.startReq.Networks).To(Equal(expectedLBNetworks()))
		Expect(conditions.IsTrue(limacluster, infrav1alpha1.ReadyCondition)).To(BeFalse())
		Expect(conditions.GetReason(limacluster, infrav1alpha1.ReadyCondition)).To(Equal(infrav1alpha1.ReasonCreating))

		// The config exists before boot, with no backends yet.
		Expect(lima.lbConfig).To(ContainSubstring("frontend control-plane"))
		Expect(lima.lbConfig).NotTo(ContainSubstring("  server "))
	})

	It("collects the control plane machine addresses as backends", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{}
		limamachine := &infrav1alpha1.LimaMachine{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-machine",
				Namespace: namespace,
				Labels: map[string]string{
					clusterv1.ClusterNameLabel:         name,
					clusterv1.MachineControlPlaneLabel: "",
				},
			},
		}
		Expect(r.Client.Create(ctx, limamachine)).To(Succeed())
		limamachine.Status.Addresses = []clusterv1.MachineAddress{
			{Type: clusterv1.MachineInternalIP, Address: "192.168.105.10"},
		}
		Expect(r.Client.Status().Update(ctx, limamachine)).To(Succeed())

		worker := &infrav1alpha1.LimaMachine{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-worker",
				Namespace: namespace,
				Labels:    map[string]string{clusterv1.ClusterNameLabel: name},
			},
		}
		Expect(r.Client.Create(ctx, worker)).To(Succeed())
		worker.Status.Addresses = []clusterv1.MachineAddress{
			{Type: clusterv1.MachineInternalIP, Address: "192.168.105.11"},
		}
		Expect(r.Client.Status().Update(ctx, worker)).To(Succeed())

		_, err := r.Reconcile(ctx, limacluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(lima.lbConfig).To(ContainSubstring("server test-machine 192.168.105.10:6443 weight 1 check check-ssl verify none"))
		Expect(lima.lbConfig).NotTo(ContainSubstring("test-worker"))
	})

	It("publishes the guest DNS name as the endpoint on the user-v2 network", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{
				Name:   lbInstanceName,
				Status: limatype.StatusRunning,
			},
			// The host-access address only gates readiness here; the
			// published endpoint is the guest DNS name.
			NetworkIPs: map[string]string{"vzNAT": "192.168.64.5"},
		}

		res, err := r.Reconcile(ctx, limacluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeZero())
		Expect(limacluster.Spec.ControlPlaneEndpoint).To(Equal(clusterv1.APIEndpoint{
			Host: "lima-" + lbInstanceName + ".internal",
			Port: 6443,
		}))
		Expect(conditions.IsTrue(limacluster, infrav1alpha1.ReadyCondition)).To(BeTrue())
		Expect(limacluster.Status.Initialization.Provisioned).NotTo(BeNil())
		Expect(*limacluster.Status.Initialization.Provisioned).To(BeTrue())
	})

	It("keeps a user-set endpoint host and completes the port", func(ctx context.Context) {
		limacluster.Spec.ControlPlaneEndpoint.Host = "api.example.com"
		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{
				Name:   lbInstanceName,
				Status: limatype.StatusRunning,
			},
			NetworkIPs: map[string]string{"vzNAT": "192.168.64.5"},
		}

		_, err := r.Reconcile(ctx, limacluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(limacluster.Spec.ControlPlaneEndpoint).To(Equal(clusterv1.APIEndpoint{
			Host: "api.example.com",
			Port: 6443,
		}))
	})

	It("requeues while the running instance holds no frontend address", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{
				Name:   lbInstanceName,
				Status: limatype.StatusRunning,
			},
		}

		res, err := r.Reconcile(ctx, limacluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(busyRetryDelay))
		Expect(limacluster.Spec.ControlPlaneEndpoint.Host).To(BeEmpty())
		Expect(conditions.IsTrue(limacluster, infrav1alpha1.ReadyCondition)).To(BeFalse())
	})

	It("deletes the load balancer instance and drops the finalizer once it is gone", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{}
		limacluster.DeletionTimestamp = ptr.To(metav1.NewTime(time.Now()))

		_, err := r.Reconcile(ctx, limacluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(lima.deleteCalled).To(BeTrue())
		Expect(controllerutil.ContainsFinalizer(limacluster, ClusterFinalizer)).To(BeFalse())
	})

	It("drops the finalizer when the load balancer is already gone", func(ctx context.Context) {
		lima.deleteErr = limactl.ErrNotFound
		lima.status = &limactl.InstanceStatus{}
		limacluster.DeletionTimestamp = ptr.To(metav1.NewTime(time.Now()))

		_, err := r.Reconcile(ctx, limacluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(lima.deleteCalled).To(BeTrue())
		Expect(controllerutil.ContainsFinalizer(limacluster, ClusterFinalizer)).To(BeFalse())
	})

	It("skips reconciliation while the cluster is paused", func(ctx context.Context) {
		cluster.Spec.Paused = ptr.To(true)
		Expect(r.Client.Update(ctx, cluster)).To(Succeed())

		_, err := r.Reconcile(ctx, limacluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(lima.startCalled).To(BeFalse())
		Expect(conditions.IsTrue(limacluster, clusterv1.PausedCondition)).To(BeTrue())
	})
})

var _ = Describe("lbEndpointHost", func() {
	It("returns the guest DNS name on the user-v2 network", func() {
		networks := []limatype.Network{{Lima: userV2NetworkName}, {VZNAT: ptr.To(true)}}
		Expect(lbEndpointHost("default-test-cluster-lb", &limactl.InstanceStatus{}, networks)).
			To(Equal("lima-default-test-cluster-lb.internal"))
	})

	It("returns the frontend IP on the shared network", func() {
		// Guest DNS does not resolve on the shared managed network.
		networks := []limatype.Network{{Lima: limactl.SharedNetworkName}}
		st := &limactl.InstanceStatus{NetworkIPs: map[string]string{"shared": "192.168.105.5"}}
		Expect(lbEndpointHost("default-test-cluster-lb", st, networks)).
			To(Equal("192.168.105.5"))
	})
})

// expectedLBNetworks returns the networks the load balancer is expected to
// be started with, resolved the way Lima resolves the VM type.
func expectedLBNetworks() []limatype.Network {
	y := &limatype.LimaYAML{}
	Expect(driverutil.ResolveVMType(y)).To(Succeed())
	networks := networksFor("darwin", *y.VMType)
	// The load balancer keeps the vzNAT host-access network (see lbNetworks).
	return append(networks, limatype.Network{VZNAT: ptr.To(true)})
}

var _ = Describe("renderHaproxyConfig", func() {
	It("renders one checked server per backend", func() {
		config, err := renderHaproxyConfig([]lbBackend{
			{Name: "cp-0", Address: "192.168.105.10"},
			{Name: "cp-1", Address: "192.168.105.11"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Count(config, "\n  server ")).To(Equal(2))
		Expect(config).To(ContainSubstring("server cp-0 192.168.105.10:6443 weight 1 check check-ssl verify none"))
		Expect(config).To(ContainSubstring("server cp-1 192.168.105.11:6443 weight 1 check check-ssl verify none"))
		Expect(config).To(ContainSubstring("bind *:6443"))
	})
})
