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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	capiutilsecret "sigs.k8s.io/cluster-api/util/secret"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
)

var _ = Describe("WorkloadKubeconfigReconciler", func() {
	const (
		name      = "test-cluster"
		namespace = "default"
		proxyURL  = "http://host.docker.internal:9785"
		// ipKubeconfig is a kubeconfig whose server is pinned to a VM IP.
		ipKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: test-cluster
  cluster:
    server: https://192.168.105.26:6443
`
	)

	const kubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: test-cluster
  cluster:
    server: https://lima-test.internal:6443
`

	var (
		scheme *runtime.Scheme
		k8s    client.Client
		r      *WorkloadKubeconfigReconciler
	)

	BeforeEach(func() {
		scheme = runtime.NewScheme()
		utilruntime.Must(clientgoscheme.AddToScheme(scheme))
		utilruntime.Must(clusterv1.AddToScheme(scheme))
		utilruntime.Must(infrav1alpha1.AddToScheme(scheme))

		k8s = fake.NewClientBuilder().WithScheme(scheme).Build()
		r = &WorkloadKubeconfigReconciler{Client: k8s, ProxyURL: proxyURL}
	})

	// secret builds a workload kubeconfig secret labeled for the predicate.
	secret := func(data map[string][]byte) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name + "-kubeconfig",
				Namespace: namespace,
				Labels:    map[string]string{clusterv1.ClusterNameLabel: name},
			},
			Data: data,
		}
	}

	It("fails on a secret whose kubeconfig value is invalid", func(ctx context.Context) {
		s := secret(map[string][]byte{capiutilsecret.KubeconfigDataName: []byte("not-a-kubeconfig")})
		Expect(k8s.Create(ctx, s)).To(Succeed())

		_, err := r.Reconcile(ctx, s)
		Expect(err).To(HaveOccurred())
	})

	It("patches the proxy-url into the kubeconfig", func(ctx context.Context) {
		s := secret(map[string][]byte{capiutilsecret.KubeconfigDataName: []byte(kubeconfig)})
		Expect(k8s.Create(ctx, s)).To(Succeed())

		res, err := r.Reconcile(ctx, s)
		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(Equal(ctrl.Result{}))

		fetched := &corev1.Secret{}
		Expect(k8s.Get(ctx, client.ObjectKeyFromObject(s), fetched)).To(Succeed())
		loaded, err := clientcmd.Load(fetched.Data[capiutilsecret.KubeconfigDataName])
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.Clusters["test-cluster"].ProxyURL).To(Equal(proxyURL))
	})

	// controlPlaneMachine builds a control-plane LimaMachine of the cluster
	// carrying the given internal address.
	controlPlaneMachine := func(machineName, ip string) *infrav1alpha1.LimaMachine {
		return &infrav1alpha1.LimaMachine{
			ObjectMeta: metav1.ObjectMeta{
				Name:      machineName,
				Namespace: namespace,
				Labels: map[string]string{
					clusterv1.ClusterNameLabel:         name,
					clusterv1.MachineControlPlaneLabel: "",
				},
			},
			Status: infrav1alpha1.LimaMachineStatus{
				Addresses: []clusterv1.MachineAddress{{
					Type:    clusterv1.MachineInternalIP,
					Address: ip,
				}},
			},
		}
	}

	It("repoints the server at the control-plane machine's current IP", func(ctx context.Context) {
		s := secret(map[string][]byte{capiutilsecret.KubeconfigDataName: []byte(ipKubeconfig)})
		Expect(k8s.Create(ctx, s)).To(Succeed())
		Expect(k8s.Create(ctx, controlPlaneMachine(name+"-cp-0", "192.168.104.55"))).To(Succeed())

		res, err := r.Reconcile(ctx, s)
		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(Equal(ctrl.Result{}))

		fetched := &corev1.Secret{}
		Expect(k8s.Get(ctx, client.ObjectKeyFromObject(s), fetched)).To(Succeed())
		loaded, err := clientcmd.Load(fetched.Data[capiutilsecret.KubeconfigDataName])
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.Clusters["test-cluster"].Server).To(Equal("https://192.168.104.55:6443"))
		Expect(loaded.Clusters["test-cluster"].ProxyURL).To(Equal(proxyURL))

		// A second pass is a no-op: the server already holds the current IP.
		_, err = r.Reconcile(ctx, fetched)
		Expect(err).NotTo(HaveOccurred())

		again := &corev1.Secret{}
		Expect(k8s.Get(ctx, client.ObjectKeyFromObject(s), again)).To(Succeed())
		Expect(again.Data[capiutilsecret.KubeconfigDataName]).To(Equal(fetched.Data[capiutilsecret.KubeconfigDataName]))
	})

	It("leaves the server alone when the cluster has several control-plane machines", func(ctx context.Context) {
		s := secret(map[string][]byte{capiutilsecret.KubeconfigDataName: []byte(ipKubeconfig)})
		Expect(k8s.Create(ctx, s)).To(Succeed())
		Expect(k8s.Create(ctx, controlPlaneMachine(name+"-cp-0", "192.168.104.55"))).To(Succeed())
		Expect(k8s.Create(ctx, controlPlaneMachine(name+"-cp-1", "192.168.104.56"))).To(Succeed())

		_, err := r.Reconcile(ctx, s)
		Expect(err).NotTo(HaveOccurred())

		fetched := &corev1.Secret{}
		Expect(k8s.Get(ctx, client.ObjectKeyFromObject(s), fetched)).To(Succeed())
		loaded, err := clientcmd.Load(fetched.Data[capiutilsecret.KubeconfigDataName])
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.Clusters["test-cluster"].Server).To(Equal("https://192.168.105.26:6443"))
		Expect(loaded.Clusters["test-cluster"].ProxyURL).To(Equal(proxyURL))
	})

	It("leaves a DNS-pinned server alone", func(ctx context.Context) {
		s := secret(map[string][]byte{capiutilsecret.KubeconfigDataName: []byte(kubeconfig)})
		Expect(k8s.Create(ctx, s)).To(Succeed())
		Expect(k8s.Create(ctx, controlPlaneMachine(name+"-cp-0", "192.168.104.55"))).To(Succeed())

		_, err := r.Reconcile(ctx, s)
		Expect(err).NotTo(HaveOccurred())

		fetched := &corev1.Secret{}
		Expect(k8s.Get(ctx, client.ObjectKeyFromObject(s), fetched)).To(Succeed())
		loaded, err := clientcmd.Load(fetched.Data[capiutilsecret.KubeconfigDataName])
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.Clusters["test-cluster"].Server).To(Equal("https://lima-test.internal:6443"))
	})
})
