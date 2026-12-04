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
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

// fakeAgent mimics lima-agent for testing: instances start out absent,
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
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, `{"version":"limactl version 2.3.0"}`)
	})
	mux.HandleFunc("GET /v1/instances", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		items := []map[string]any{}
		for name, inst := range f.instances {
			inst["name"] = name
			items = append(items, inst)
		}
		b, _ := json.Marshal(items)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(b)
	})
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
		resp := map[string]any{"name": name, "exists": false}
		if inst, ok := f.instances[name]; ok {
			resp["exists"] = true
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
		delete(f.instances, name)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"action":"delete","state":"Running"}`))
	})
	return mux
}

func write(w http.ResponseWriter, code int, body string) {
	w.WriteHeader(code)
	_, _ = w.Write([]byte(body))
}

func newTestAdapter(t *testing.T) (*Adapter, *fakeAgent) {
	t.Helper()
	f := &fakeAgent{instances: map[string]map[string]any{}, opRunning: map[string]bool{}}
	base := f.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		base.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	a := New(srv.URL, "test-token")
	return a, f
}

func TestTokenIsTrimmed(t *testing.T) {
	// Tokens read from files often carry a trailing newline; the adapter
	// must trim it, otherwise the Authorization header is invalid.
	f := &fakeAgent{instances: map[string]map[string]any{}, opRunning: map[string]bool{}}
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	a := New(srv.URL, "test-token\n")
	if _, err := a.Version(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestVersion(t *testing.T) {
	a, _ := newTestAdapter(t)
	v, err := a.Version(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v != "limactl version 2.3.0" {
		t.Fatalf("got %q", v)
	}
}

func TestStartReturnsBusyOnConflict(t *testing.T) {
	a, f := newTestAdapter(t)
	// Simulate an operation already in flight: the first Start must
	// return ErrBusy instead of blocking or failing the reconcile.
	f.busyOnce = true
	f.opRunning["vm1"] = true

	err := a.Start(context.Background(), limactl.StartOptions{
		Name:      "vm1",
		Image:     "default",
		CPUs:      2,
		MemoryGiB: 4,
		DiskGiB:   10,
	})
	if !errors.Is(err, limactl.ErrBusy) {
		t.Fatalf("expected ErrBusy, got %v", err)
	}

	// Once the agent is free, Start is accepted and the instance shows up.
	if err := a.Start(context.Background(), limactl.StartOptions{Name: "vm1", Image: "default"}); err != nil {
		t.Fatal(err)
	}
	inst, err := a.Get(context.Background(), "vm1")
	if err != nil {
		t.Fatal(err)
	}
	if !inst.IsRunning() {
		t.Fatalf("expected running instance, got %+v", inst)
	}
}

func TestStartInvalidName(t *testing.T) {
	a, _ := newTestAdapter(t)
	err := a.Start(context.Background(), limactl.StartOptions{Name: "Bad_Name", Image: "default"})
	if err == nil || !strings.Contains(err.Error(), "invalid Lima instance name") {
		t.Fatalf("expected invalid name error, got %v", err)
	}
}

func TestGetNotFound(t *testing.T) {
	a, _ := newTestAdapter(t)
	_, err := a.Get(context.Background(), "nope")
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), limactl.ErrInstanceNotFound.Error()) {
		t.Fatalf("expected ErrInstanceNotFound, got %v", err)
	}
}

func TestListAndDelete(t *testing.T) {
	a, f := newTestAdapter(t)
	ctx := context.Background()
	if err := a.Start(ctx, limactl.StartOptions{Name: "vm2", Image: "default"}); err != nil {
		t.Fatal(err)
	}
	instances, err := a.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 1 || instances[0].Name != "vm2" {
		t.Fatalf("unexpected list: %+v", instances)
	}
	f.mu.Lock()
	delete(f.instances, "vm2") // simulate the host deleting it
	f.mu.Unlock()
	if err := a.Delete(ctx, "vm2", false); err != nil {
		t.Fatal(err)
	}
}
