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
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ConnectProxy", func() {
	var p *ConnectProxy

	BeforeEach(func() {
		cache := NewAddressCache()
		cache.Set("lima-default-test-cluster-lb", "192.168.105.2")
		cache.Set("lima-default-test-machine", "192.168.105.10")

		p = &ConnectProxy{Addresses: cache}
	})

	It("passes IP targets through", func() {
		addr, err := p.resolve("192.168.1.5:6443")
		Expect(err).NotTo(HaveOccurred())
		Expect(addr).To(Equal("192.168.1.5:6443"))
	})

	It("resolves the load balancer hostname from the address cache", func() {
		for _, host := range []string{"lima-default-test-cluster-lb.local", "lima-default-test-cluster-lb"} {
			addr, err := p.resolve(host + ":6443")
			Expect(err).NotTo(HaveOccurred())
			Expect(addr).To(Equal("192.168.105.2:6443"))
		}
	})

	It("resolves machine hostnames from the address cache", func() {
		addr, err := p.resolve("lima-default-test-machine.local:6443")
		Expect(err).NotTo(HaveOccurred())
		Expect(addr).To(Equal("192.168.105.10:6443"))
	})

	It("serves the address once the cache is updated", func() {
		p.Addresses.Set("lima-default-test-machine", "192.168.105.20")

		addr, err := p.resolve("lima-default-test-machine.local:6443")
		Expect(err).NotTo(HaveOccurred())
		Expect(addr).To(Equal("192.168.105.20:6443"))
	})

	It("rejects unknown hosts", func() {
		_, err := p.resolve("no-such-instance.local:6443")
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

	It("tunnels CONNECT to the address from the cache", func() {
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("hello"))
		}))
		DeferCleanup(upstream.Close)

		p.Addresses.Set("lima-default-test-cluster-lb", "127.0.0.1")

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
})
