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

package main

import (
	"context"
	"encoding/json/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lima-vm/lima/v2/pkg/networks"
	"github.com/lima-vm/lima/v2/pkg/store"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

func TestLimaAgent(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "limactl-agent suite")
}

var validLimaYAML = `
arch: ` + hostArch() + `
vmType: qemu
cpus: 2
memory: 4GiB
disk: 20GiB
images:
- location: https://example.com/nowhere.img
`

func hostArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	}

	return runtime.GOARCH
}

// newTestLimaHome creates a LIMA_HOME with a valid instance ("good")
// and a broken one ("broken", invalid YAML), and points the test at it.
// The "missing" instance is deliberately absent.
func newTestLimaHome() {
	t := GinkgoT()
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)

	if err := os.MkdirAll(filepath.Join(limaHome, "good"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(limaHome, "good", "lima.yaml"), []byte(validLimaYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(limaHome, "broken"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(limaHome, "broken", "lima.yaml"), []byte("arch: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newAgent() *agent {
	return &agent{opTimeout: 30 * time.Second, ops: map[string]*trackedOp{}}
}

var _ = Describe("limactl-agent", func() {
	var a *agent

	BeforeEach(func() {
		newTestLimaHome()

		a = newAgent()
	})

	Describe("HTTP handlers", func() {
		var srv *httptest.Server

		BeforeEach(func() {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /v1/instances/{name}", a.get)
			srv = httptest.NewServer(mux)
			DeferCleanup(srv.Close)
		})

		It("returns the record of an existing instance", func() {
			resp, err := http.Get(srv.URL + "/v1/instances/good")
			Expect(err).NotTo(HaveOccurred(), "GET /v1/instances/good must be reachable: %v", err)

			defer func() { _ = resp.Body.Close() }()

			var st limactl.InstanceStatus
			Expect(json.UnmarshalRead(resp.Body, &st)).To(Succeed(), "the get response must decode into limactl.InstanceStatus")
			Expect(st.Instance).NotTo(BeNil(), "an existing instance must carry its record")
			Expect(st.Instance.Name).To(Equal("good"), "the record must be the requested instance")
		})

		It("returns exists=false for a missing instance", func() {
			resp, err := http.Get(srv.URL + "/v1/instances/missing")
			Expect(err).NotTo(HaveOccurred(), "GET /v1/instances/missing must be reachable: %v", err)

			defer func() { _ = resp.Body.Close() }()

			var st limactl.InstanceStatus
			Expect(json.UnmarshalRead(resp.Body, &st)).To(Succeed(), "the get response must decode into limactl.InstanceStatus")
			Expect(st.Instance).To(BeNil(), "a missing instance must not carry an instance record")
		})

		It("returns a broken instance with its errors", func() {
			resp, err := http.Get(srv.URL + "/v1/instances/broken")
			Expect(err).NotTo(HaveOccurred(), "GET /v1/instances/broken must be reachable: %v", err)

			defer func() { _ = resp.Body.Close() }()

			var st limactl.InstanceStatus
			Expect(json.UnmarshalRead(resp.Body, &st)).To(Succeed(), "the get response must decode into limactl.InstanceStatus")
			Expect(st.Instance).NotTo(BeNil(), "a broken instance must carry its record")
			Expect(st.Instance.Errors).NotTo(BeEmpty(), "the record must surface the YAML load error so clients can see why it is broken")
		})

		It("resolves LIMA_HOME through the store the same way", func() {
			Expect(store.Directory()).NotTo(BeEmpty(), "store.Directory must resolve the LIMA_HOME set by the test")
		})
	})
})

var _ = Describe("operation launch", func() {
	It("rejects a second operation while one runs", func() {
		a := newAgent()
		release := make(chan struct{})

		DeferCleanup(func() { close(release) })
		a.launch(httptest.NewRecorder(), "good", opStart, func(ctx context.Context) error {
			<-release
			return nil
		})

		rec := httptest.NewRecorder()
		a.launch(rec, "good", opStart, func(ctx context.Context) error { return nil })
		Expect(rec.Code).To(Equal(http.StatusConflict), "a concurrent operation must be rejected with 409")
	})

	It("preempts a running operation when asked", func() {
		a := newAgent()
		cancelled := make(chan struct{})

		a.launch(httptest.NewRecorder(), "good", opStart, func(ctx context.Context) error {
			<-ctx.Done()
			close(cancelled)

			return ctx.Err()
		})

		rec := httptest.NewRecorder()
		deleted := make(chan struct{})

		a.launch(rec, "good", opDelete, func(ctx context.Context) error {
			close(deleted)
			return nil
		})
		Expect(rec.Code).To(Equal(http.StatusAccepted), "the preempting delete must be accepted")

		Eventually(func() bool {
			select {
			case <-cancelled:
				return true
			default:
				return false
			}
		}).Should(BeTrue(), "the in-flight operation must be cancelled")
		Eventually(func() bool {
			select {
			case <-deleted:
				return true
			default:
				return false
			}
		}).Should(BeTrue(), "the delete must proceed once the cancelled operation settles")
	})
})

var _ = Describe("managed network leases", func() {
	const mac = "52:55:0a:1b:2c:3d"

	It("reads the IP leased to the instance MAC", func() {
		dir := GinkgoT().TempDir()
		leases := "# dnsmasq lease file\n1733750000 " + mac + " 192.168.105.2 lima-shared-vm *\n"
		Expect(os.WriteFile(filepath.Join(dir, "shared_"+networks.LimaPrivilegedNet+".leases"), []byte(leases), 0o644)).To(Succeed())
		cfg := networks.Config{Paths: networks.Paths{VarRun: dir}}
		ip, ok := managedNetworkIP(cfg, "shared", strings.ToUpper(mac))
		Expect(ok).To(BeTrue(), "the lease must match the MAC regardless of case")
		Expect(ip).To(Equal("192.168.105.2"))
	})

	It("reports no address when the lease file is absent", func() {
		cfg := networks.Config{Paths: networks.Paths{VarRun: GinkgoT().TempDir()}}
		_, ok := managedNetworkIP(cfg, "shared", mac)
		Expect(ok).To(BeFalse())
	})
})

var _ = Describe("removeStaleSocket", func() {
	It("removes a stale socket file", func() {
		path := filepath.Join(GinkgoT().TempDir(), "agent.sock")
		Expect(os.WriteFile(path, []byte("stale"), 0o600)).To(Succeed())

		removeStaleSocket(path)

		_, err := os.Stat(path)
		Expect(os.IsNotExist(err)).To(BeTrue(), "the stale socket must be removed on exit")
	})

	It("leaves a live listener untouched", func() {
		path := filepath.Join(GinkgoT().TempDir(), "agent.sock")
		ln, err := net.Listen("unix", path)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = ln.Close() })

		removeStaleSocket(path)

		_, err = os.Stat(path)
		Expect(err).NotTo(HaveOccurred(), "a live socket must survive cleanup")
	})
})

var _ = Describe("CONNECT target resolution", func() {
	It("passes IP literals through", func() {
		addr, err := resolveConnectTarget(context.Background(), "192.168.105.2:6443")
		Expect(err).NotTo(HaveOccurred())
		Expect(addr).To(Equal("192.168.105.2:6443"))
	})

	It("prefers the vzNAT address", func() {
		ip, ok := pickNetworkIP(map[string]string{limactl.VZNATNetworkName: "192.168.104.2", "shared": "192.168.105.2"})
		Expect(ok).To(BeTrue())
		Expect(ip).To(Equal("192.168.104.2"))
	})

	It("falls back to the first network in sorted order", func() {
		ip, ok := pickNetworkIP(map[string]string{"user-v2": "192.168.104.2", "shared": "192.168.105.2"})
		Expect(ok).To(BeTrue())
		Expect(ip).To(Equal("192.168.105.2"))
	})

	It("reports no address when no network resolved", func() {
		_, ok := pickNetworkIP(map[string]string{})
		Expect(ok).To(BeFalse())
	})
})
