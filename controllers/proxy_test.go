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
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

var _ = Describe("ConnectProxy", func() {
	var p *ConnectProxy

	BeforeEach(func(ctx context.Context) {
		scheme := runtime.NewScheme()
		utilruntime.Must(clientgoscheme.AddToScheme(scheme))
		utilruntime.Must(clusterv1.AddToScheme(scheme))
		utilruntime.Must(infrav1alpha1.AddToScheme(scheme))

		k8s := fake.NewClientBuilder().
			WithScheme(scheme).
			WithStatusSubresource(&infrav1alpha1.LimaCluster{}, &infrav1alpha1.LimaMachine{}).
			Build()

		cluster := &infrav1alpha1.LimaCluster{ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "default"}}
		Expect(k8s.Create(ctx, cluster)).To(Succeed())
		cluster.Status.LoadBalancerAddress = "192.168.105.2"
		Expect(k8s.Status().Update(ctx, cluster)).To(Succeed())

		machine := &infrav1alpha1.LimaMachine{ObjectMeta: metav1.ObjectMeta{Name: "test-machine", Namespace: "default"}}
		Expect(k8s.Create(ctx, machine)).To(Succeed())
		machine.Status.Addresses = []clusterv1.MachineAddress{
			{Type: clusterv1.MachineInternalIP, Address: "192.168.105.10"},
			{Type: clusterv1.MachineInternalIP, Address: "192.168.105.11"},
		}
		Expect(k8s.Status().Update(ctx, machine)).To(Succeed())

		p = &ConnectProxy{Client: k8s}
	})

	It("passes IP targets through", func(ctx context.Context) {
		addr, err := p.resolve(ctx, "192.168.1.5:6443")
		Expect(err).NotTo(HaveOccurred())
		Expect(addr).To(Equal("192.168.1.5:6443"))
	})

	It("resolves the load balancer hostname from LimaCluster status", func(ctx context.Context) {
		for _, host := range []string{"lima-default-test-cluster-lb.local", "lima-default-test-cluster-lb"} {
			addr, err := p.resolve(ctx, host+":6443")
			Expect(err).NotTo(HaveOccurred())
			Expect(addr).To(Equal("192.168.105.2:6443"))
		}
	})

	It("resolves machine hostnames from LimaMachine status", func(ctx context.Context) {
		addr, err := p.resolve(ctx, "lima-default-test-machine.local:6443")
		Expect(err).NotTo(HaveOccurred())
		Expect(addr).To(Equal("192.168.105.10:6443"))
	})

	It("rejects unknown hosts", func(ctx context.Context) {
		_, err := p.resolve(ctx, "no-such-instance.local:6443")
		Expect(err).To(HaveOccurred())
	})

	It("rejects non-CONNECT requests", func() {
		srv := httptest.NewServer(p.handler())
		DeferCleanup(srv.Close)

		resp, err := http.Get(srv.URL)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = resp.Body.Close() })
		Expect(resp.StatusCode).To(Equal(http.StatusMethodNotAllowed))
	})

	It("tunnels CONNECT to the address from status", func(ctx context.Context) {
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("hello"))
		}))
		DeferCleanup(upstream.Close)

		cluster := &infrav1alpha1.LimaCluster{}
		Expect(p.Client.Get(ctx, client.ObjectKey{Namespace: "default", Name: "test-cluster"}, cluster)).To(Succeed())
		cluster.Status.LoadBalancerAddress = "127.0.0.1"
		Expect(p.Client.Status().Update(ctx, cluster)).To(Succeed())

		srv := httptest.NewServer(p.handler())
		DeferCleanup(srv.Close)

		proxyURL, err := url.Parse(srv.URL)
		Expect(err).NotTo(HaveOccurred())

		client := &http.Client{Transport: &http.Transport{
			Proxy:             http.ProxyURL(proxyURL),
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test upstream only
			DisableKeepAlives: true,
		}}

		u, err := url.Parse(upstream.URL)
		Expect(err).NotTo(HaveOccurred())
		_, port, err := net.SplitHostPort(u.Host)
		Expect(err).NotTo(HaveOccurred())

		resp, err := client.Get("https://lima-default-test-cluster-lb.local:" + port + "/")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = resp.Body.Close() })
		Expect(resp.StatusCode).To(Equal(http.StatusOK))

		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(Equal("hello"))
	})

	It("serves cached addresses until the TTL expires", func(ctx context.Context) {
		p.cacheTTL = 100 * time.Millisecond

		addr, err := p.resolve(ctx, "lima-default-test-machine.local:6443")
		Expect(err).NotTo(HaveOccurred())
		Expect(addr).To(Equal("192.168.105.10:6443"))

		machine := &infrav1alpha1.LimaMachine{}
		Expect(p.Client.Get(ctx, client.ObjectKey{Namespace: "default", Name: "test-machine"}, machine)).To(Succeed())
		machine.Status.Addresses = []clusterv1.MachineAddress{
			{Type: clusterv1.MachineInternalIP, Address: "192.168.105.20"},
		}
		Expect(p.Client.Status().Update(ctx, machine)).To(Succeed())

		addr, err = p.resolve(ctx, "lima-default-test-machine.local:6443")
		Expect(err).NotTo(HaveOccurred())
		Expect(addr).To(Equal("192.168.105.10:6443"))

		Eventually(func(g Gomega) string {
			got, err := p.resolve(ctx, "lima-default-test-machine.local:6443")
			g.Expect(err).NotTo(HaveOccurred())

			return got
		}).WithTimeout(2 * time.Second).WithPolling(20 * time.Millisecond).Should(Equal("192.168.105.20:6443"))
	})

	It("does not cache failures", func(ctx context.Context) {
		_, err := p.resolve(ctx, "lima-default-late-machine.local:6443")
		Expect(err).To(HaveOccurred())

		machine := &infrav1alpha1.LimaMachine{ObjectMeta: metav1.ObjectMeta{Name: "late-machine", Namespace: "default"}}
		Expect(p.Client.Create(ctx, machine)).To(Succeed())
		machine.Status.Addresses = []clusterv1.MachineAddress{
			{Type: clusterv1.MachineInternalIP, Address: "192.168.105.30"},
		}
		Expect(p.Client.Status().Update(ctx, machine)).To(Succeed())

		addr, err := p.resolve(ctx, "lima-default-late-machine.local:6443")
		Expect(err).NotTo(HaveOccurred())
		Expect(addr).To(Equal("192.168.105.30:6443"))
	})
})
