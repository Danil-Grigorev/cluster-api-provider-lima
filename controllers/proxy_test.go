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
	"bufio"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ConnectProxy", func() {
	var socketPath string

	BeforeEach(func() {
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("hello"))
		}))
		DeferCleanup(tlsSrv.Close)

		socketPath = filepath.Join(GinkgoT().TempDir(), "agent.sock")

		ln, err := net.Listen("unix", socketPath)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = ln.Close() })

		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}

				go func() {
					defer func() { _ = conn.Close() }()

					reader := bufio.NewReader(conn)

					request, err := http.ReadRequest(reader)
					if err != nil {
						return
					}

					if request.Method != http.MethodConnect {
						_, _ = conn.Write([]byte("HTTP/1.1 405 Method Not Allowed\r\n\r\n"))

						return
					}

					_, _ = conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))

					secure := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{tlsSrv.TLS.Certificates[0]}})
					if err := secure.Handshake(); err != nil {
						return
					}

					if _, err := http.ReadRequest(bufio.NewReader(secure)); err != nil {
						return
					}

					_, _ = secure.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhello"))
				}()
			}
		}()
	})

	It("rejects non-CONNECT requests", func() {
		srv := httptest.NewServer((&ConnectProxy{}).handler(socketPath))
		DeferCleanup(srv.Close)

		resp, err := http.Get(srv.URL)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = resp.Body.Close() })
		Expect(resp.StatusCode).To(Equal(http.StatusMethodNotAllowed))
	})

	It("tunnels CONNECT through the agent socket", func() {
		srv := httptest.NewServer((&ConnectProxy{}).handler(socketPath))
		DeferCleanup(srv.Close)

		proxyURL, err := url.Parse(srv.URL)
		Expect(err).NotTo(HaveOccurred())

		client := &http.Client{Transport: &http.Transport{
			Proxy:             http.ProxyURL(proxyURL),
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test upstream only
			DisableKeepAlives: true,
		}}

		resp, err := client.Get("https://example.local:6443/")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = resp.Body.Close() })
		Expect(resp.StatusCode).To(Equal(http.StatusOK))

		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(Equal("hello"))
	})

	It("reports a missing agent socket", func() {
		srv := httptest.NewServer((&ConnectProxy{}).handler(filepath.Join(GinkgoT().TempDir(), "absent.sock")))
		DeferCleanup(srv.Close)

		proxyURL, err := url.Parse(srv.URL)
		Expect(err).NotTo(HaveOccurred())

		client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
		_, err = client.Get("https://example.local:6443/")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("Bad Gateway"))
	})
})

func TestProxyDefaults(t *testing.T) {
	if DefaultProxyAddr != ":9785" {
		t.Errorf("DefaultProxyAddr = %q, want :9785", DefaultProxyAddr)
	}

	if !strings.HasPrefix(DefaultProxyURL, "http://") || !strings.Contains(DefaultProxyURL, ":9785") {
		t.Errorf("DefaultProxyURL = %q, want an http URL on :9785", DefaultProxyURL)
	}

	if AgentSocketPath != "/var/run/lima-agent/agent.sock" {
		t.Errorf("AgentSocketPath = %q, want /var/run/lima-agent/agent.sock", AgentSocketPath)
	}
}
