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

package adapter

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

func TestAdapter(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "adapter suite")
}

// fakeAgent mimics limactl-agent for testing: instances start out absent,
// a start request flips them to Running after one poll, delete removes them.
type fakeAgent struct {
	mu            sync.Mutex
	instances     map[string]map[string]any
	opRunning     map[string]bool
	busyOnce      bool
	pendingCreate string // instance to materialize on the next GET after a 409
}

func (f *fakeAgent) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/instances/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")

		f.mu.Lock()
		defer f.mu.Unlock()
		// Materialize an instance whose creation was reported as busy.
		if f.pendingCreate == name {
			f.instances[name] = map[string]any{
				"name":   name,
				"status": "Running",
				"cpus":   2,
			}
			f.pendingCreate = ""
			f.opRunning[name] = false
		}

		resp := map[string]any{"operation": nil}
		if inst, ok := f.instances[name]; ok {
			resp["instance"] = inst
		}

		if f.opRunning[name] {
			resp["operation"] = map[string]any{"action": "start", "state": "Running"}
		}

		b, _ := json.Marshal(resp)

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(b)
	})
	mux.HandleFunc("POST /v1/instances/{name}/start", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")

		f.mu.Lock()
		defer f.mu.Unlock()

		if f.busyOnce {
			f.busyOnce = false
			f.pendingCreate = name

			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"operation in progress"}`))

			return
		}

		var body struct {
			Template string  `json:"template"`
			CPUs     int32   `json:"cpus"`
			Memory   float32 `json:"memory"`
			Disk     float32 `json:"disk"`
		}

		_ = json.NewDecoder(r.Body).Decode(&body)

		if body.Template == "" {
			body.Template = "default"
		}

		f.instances[name] = map[string]any{
			"name":   name,
			"status": "Running",
			"cpus":   body.CPUs,
		}

		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"action":"start","state":"Running"}`))
	})
	mux.HandleFunc("DELETE /v1/instances/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")

		f.mu.Lock()
		defer f.mu.Unlock()

		if _, ok := f.instances[name]; !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"instance not found"}`))

			return
		}

		delete(f.instances, name)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"action":"delete","state":"Running"}`))
	})
	mux.HandleFunc("GET /v1/host", func(w http.ResponseWriter, _ *http.Request) {
		b, _ := json.Marshal(limactl.HostDefaults{CPUs: 4, MemoryBytes: 4 * 1024 * 1024 * 1024, Arch: "arm64", OS: "darwin"})

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(b)
	})

	return mux
}

// newTestAdapter returns an Adapter wired to a fake agent. The agent
// has no authentication: connecting to it is the only requirement.
func newTestAdapter() (*Adapter, *fakeAgent, *httptest.Server) {
	f := &fakeAgent{instances: map[string]map[string]any{}, opRunning: map[string]bool{}}
	srv := httptest.NewServer(f.handler())

	GinkgoHelper()

	a := New(srv.URL)

	return a, f, srv
}

var _ = Describe("Adapter", func() {
	var (
		a   *Adapter
		f   *fakeAgent
		srv *httptest.Server
		ctx = context.Background()
	)

	BeforeEach(func() {
		a, f, srv = newTestAdapter()
		DeferCleanup(srv.Close)
	})

	It("returns ErrBusy when an operation is already in flight", func() {
		// Simulate an operation already in flight: the first Start must
		// return ErrBusy instead of blocking or failing the reconcile.
		f.busyOnce = true
		f.opRunning["vm1"] = true

		err := a.Start(ctx, "vm1", limactl.StartRequest{
			Template: "default",
			CPUs:     2,
			Memory:   4,
			Disk:     10,
		})
		Expect(err).To(MatchError(limactl.ErrBusy), "Start while an operation is in flight must return ErrBusy, got: %v", err)

		// Once the agent is free, Start is accepted and the instance shows up.
		Expect(a.Start(ctx, "vm1", limactl.StartRequest{Template: "default"})).To(Succeed(), "Start must be accepted once the agent is free")
		st, err := a.GetStatus(ctx, "vm1")
		Expect(err).NotTo(HaveOccurred(), "GetStatus must succeed after a successful Start: %v", err)
		Expect(limactl.IsRunning(st.Instance)).To(BeTrue(), "expected a running instance, got %+v", st.Instance)
	})

	It("deletes instances", func() {
		Expect(a.Start(ctx, "vm2", limactl.StartRequest{Template: "default"})).To(Succeed(), "Start of vm2 must be accepted by the fake agent")
		Expect(a.Delete(ctx, "vm2")).To(Succeed(), "Delete must be accepted for an existing instance")

		// Deleting an already gone instance reports ErrNotFound so the
		// controller can treat it as the instance already being gone.
		Expect(a.Delete(ctx, "vm2")).To(MatchError(limactl.ErrNotFound), "Delete of a missing instance must report ErrNotFound")
		st, err := a.GetStatus(ctx, "vm2")
		Expect(err).NotTo(HaveOccurred(), "GetStatus of a missing instance must succeed: %v", err)
		Expect(st.Instance).To(BeNil(), "a missing instance must report no instance")
	})

	It("fetches the host defaults", func() {
		d, err := a.HostDefaults(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(d).To(Equal(&limactl.HostDefaults{CPUs: 4, MemoryBytes: 4 * 1024 * 1024 * 1024, Arch: "arm64", OS: "darwin"}))
	})

	It("talks to the agent over a Unix socket", func() {
		f := &fakeAgent{instances: map[string]map[string]any{}, opRunning: map[string]bool{}}
		socketPath := filepath.Join(GinkgoT().TempDir(), "agent.sock")
		ln, err := net.Listen("unix", socketPath)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = ln.Close() })

		go func() { _ = http.Serve(ln, f.handler()) }()

		a := NewSocket(socketPath)
		Expect(a.Start(ctx, "vm3", limactl.StartRequest{Template: "default"})).To(Succeed())
		st, err := a.GetStatus(ctx, "vm3")
		Expect(err).NotTo(HaveOccurred())
		Expect(limactl.IsRunning(st.Instance)).To(BeTrue())
	})
})
