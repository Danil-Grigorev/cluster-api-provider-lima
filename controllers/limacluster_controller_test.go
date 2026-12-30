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

	"github.com/lima-vm/lima/v2/pkg/limatype"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

var _ = Describe("LimaClusterReconciler", func() {
	const (
		name      = "test-cluster"
		namespace = "default"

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
		limacluster.UID = "11111111-1111-1111-1111-111111111111"
		limacluster.Spec.VMType = new("vz")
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
		lima = &fakeLimaClient{}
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
		Expect(lima.startReq.Provision).To(Equal([]limactl.Provision{limactl.DNSProvision()}))
		Expect(conditions.IsTrue(limacluster, infrav1alpha1.ReadyCondition)).To(BeFalse())
		Expect(conditions.GetReason(limacluster, infrav1alpha1.ReadyCondition)).To(Equal(infrav1alpha1.ReasonCreating))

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

		svc := &corev1.Service{}
		err = r.Get(ctx, client.ObjectKey{Namespace: "cali-system", Name: "lima-default-test-machine"}, svc)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("publishes the guest DNS name as the endpoint", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{
				Name:   lbInstanceName,
				Status: limatype.StatusRunning,
			},
			NetworkIPs: map[string]string{
				limactl.UserV2NetworkName: "192.168.105.2",
				limactl.VZNATNetworkName:  "192.168.104.2",
			},
		}

		res, err := r.Reconcile(ctx, limacluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeZero())
		Expect(limacluster.Spec.ControlPlaneEndpoint).To(Equal(clusterv1.APIEndpoint{
			Host: "lima-" + lbInstanceName + ".local",
			Port: 6443,
		}))
		Expect(conditions.IsTrue(limacluster, infrav1alpha1.ReadyCondition)).To(BeTrue())
		Expect(limacluster.Status.Initialization.Provisioned).NotTo(BeNil())
		Expect(*limacluster.Status.Initialization.Provisioned).To(BeTrue())
		Expect(limacluster.Status.LoadBalancerAddress).To(Equal("192.168.104.2"))

		svc := &corev1.Service{}
		Expect(r.Get(ctx, client.ObjectKey{Namespace: "cali-system", Name: "lima-" + lbInstanceName}, svc)).To(Succeed())
		Expect(svc.OwnerReferences).To(HaveLen(1))
		Expect(svc.OwnerReferences[0].APIVersion).To(Equal(infrav1alpha1.GroupVersion.String()))
		Expect(svc.OwnerReferences[0].Kind).To(Equal(infrav1alpha1.LimaClusterKind))
		Expect(svc.OwnerReferences[0].Name).To(Equal(name))
		Expect(svc.OwnerReferences[0].UID).To(Equal(limacluster.UID))
		Expect(*svc.OwnerReferences[0].Controller).To(BeTrue())

		slice := &discoveryv1.EndpointSlice{}
		Expect(r.Get(ctx, client.ObjectKey{Namespace: "cali-system", Name: "lima-" + lbInstanceName}, slice)).To(Succeed())
		Expect(slice.OwnerReferences).To(HaveLen(1))
		Expect(slice.OwnerReferences[0].APIVersion).To(Equal(infrav1alpha1.GroupVersion.String()))
		Expect(slice.OwnerReferences[0].Kind).To(Equal(infrav1alpha1.LimaClusterKind))
		Expect(slice.OwnerReferences[0].Name).To(Equal(name))
		Expect(slice.OwnerReferences[0].UID).To(Equal(limacluster.UID))
		Expect(*slice.OwnerReferences[0].Controller).To(BeTrue())
		Expect(slice.Endpoints).To(HaveLen(1))
		Expect(slice.Endpoints[0].Addresses).To(Equal([]string{"192.168.104.2"}))
	})

	It("keeps a user-set endpoint host and completes the port", func(ctx context.Context) {
		limacluster.Spec.ControlPlaneEndpoint.Host = "api.example.com"
		lima.status = &limactl.InstanceStatus{
			Instance: &limatype.Instance{
				Name:   lbInstanceName,
				Status: limatype.StatusRunning,
			},
			NetworkIPs: map[string]string{
				limactl.UserV2NetworkName: "192.168.105.2",
				limactl.VZNATNetworkName:  "192.168.104.2",
			},
		}

		_, err := r.Reconcile(ctx, limacluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(limacluster.Spec.ControlPlaneEndpoint).To(Equal(clusterv1.APIEndpoint{
			Host: "api.example.com",
			Port: 6443,
		}))
	})

	It("deletes the load balancer instance and drops the finalizer once it is gone", func(ctx context.Context) {
		lima.status = &limactl.InstanceStatus{}
		limacluster.DeletionTimestamp = new(metav1.NewTime(time.Now()))

		_, err := r.Reconcile(ctx, limacluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(lima.deleteCalled).To(BeTrue())
		Expect(controllerutil.ContainsFinalizer(limacluster, ClusterFinalizer)).To(BeFalse())
	})

	It("drops the finalizer when the load balancer is already gone", func(ctx context.Context) {
		lima.deleteErr = limactl.ErrNotFound
		lima.status = &limactl.InstanceStatus{}
		limacluster.DeletionTimestamp = new(metav1.NewTime(time.Now()))

		_, err := r.Reconcile(ctx, limacluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(lima.deleteCalled).To(BeTrue())
		Expect(controllerutil.ContainsFinalizer(limacluster, ClusterFinalizer)).To(BeFalse())
	})

	It("skips reconciliation while the cluster is paused", func(ctx context.Context) {
		cluster.Spec.Paused = new(true)
		Expect(r.Client.Update(ctx, cluster)).To(Succeed())

		_, err := r.Reconcile(ctx, limacluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(lima.startCalled).To(BeFalse())
		Expect(conditions.IsTrue(limacluster, clusterv1.PausedCondition)).To(BeTrue())
	})
})

var _ = Describe("lbHostname", func() {
	It("returns the guest DNS name", func() {
		Expect(lbHostname("default-test-cluster-lb")).
			To(Equal("lima-default-test-cluster-lb.local"))
	})
})

var _ = Describe("lbAddress", func() {
	It("prefers the vzNAT address", func() {
		ip, ok := lbAddress(map[string]string{"lima": "192.168.5.2", limactl.VZNATNetworkName: "192.168.105.2"})
		Expect(ok).To(BeTrue())
		Expect(ip).To(Equal("192.168.105.2"))
	})

	It("falls back to a named network when vzNAT is absent", func() {
		ip, ok := lbAddress(map[string]string{"shared": "192.168.105.2"})
		Expect(ok).To(BeTrue())
		Expect(ip).To(Equal("192.168.105.2"))
	})

	It("reports no address for an empty network set", func() {
		_, ok := lbAddress(map[string]string{})
		Expect(ok).To(BeFalse())
	})
})

func expectedLBNetworks() []limatype.Network {
	return []limatype.Network{{Lima: limactl.UserV2NetworkName}, {VZNAT: new(true)}}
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
