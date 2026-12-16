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

// Package adapter provides the limactl.Client implementation used by
// Package adapter implements limactl.Client by talking to the
// host-side lima-agent (cmd/lima-agent) over HTTP.
package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

// Adapter is a limactl.Client that talks to a host-side lima-agent.
type Adapter struct {
	base string
	http *http.Client
}

// Compile-time check.
var _ limactl.Client = &Adapter{}

// New returns an Adapter for the given HTTP endpoint. The agent has no
// authentication: like the Docker daemon socket, being able to connect
// to it is the only requirement.
func New(endpoint string) *Adapter {
	return &Adapter{
		http: &http.Client{Timeout: 30 * time.Second},
		base: strings.TrimRight(endpoint, "/"),
	}
}

// Start issues a start operation for the instance name; ErrBusy if one
// is already in flight.
func (a *Adapter) Start(ctx context.Context, name string, req limactl.StartRequest) error {
	if err := a.do(ctx, http.MethodPost, "/v1/instances/"+name+"/start", req, nil, http.StatusAccepted); err != nil {
		return fmt.Errorf("failed to start lima instance %q: %w", name, err)
	}

	return nil
}

// Prepare issues a prepare operation for the instance name; ErrBusy if
// one is already in flight.
func (a *Adapter) Prepare(ctx context.Context, name string, req limactl.StartRequest) error {
	if err := a.do(ctx, http.MethodPost, "/v1/instances/"+name+"/prepare", req, nil, http.StatusAccepted); err != nil {
		return fmt.Errorf("failed to prepare lima instance %q: %w", name, err)
	}

	return nil
}

// Restart issues a restart operation for the instance; ErrBusy if one
// is already in flight.
func (a *Adapter) Restart(ctx context.Context, name string) error {
	if err := a.do(ctx, http.MethodPost, "/v1/instances/"+name+"/restart", nil, nil, http.StatusAccepted); err != nil {
		return fmt.Errorf("failed to restart lima instance %q: %w", name, err)
	}
	return nil
}

// Update issues an update operation for the instance; ErrBusy if one
// is already in flight.
func (a *Adapter) Update(ctx context.Context, name string, req limactl.StartRequest) error {
	if err := a.do(ctx, http.MethodPut, "/v1/instances/"+name, req, nil, http.StatusAccepted); err != nil {
		return fmt.Errorf("failed to update lima instance %q: %w", name, err)
	}
	return nil
}

// Delete issues a delete operation for the instance; ErrBusy if one is
// already in flight, ErrNotFound if the instance does not exist.
func (a *Adapter) Delete(ctx context.Context, name string) error {
	if err := a.do(ctx, http.MethodDelete, "/v1/instances/"+name, nil, nil, http.StatusAccepted); err != nil {
		return fmt.Errorf("failed to delete lima instance %q: %w", name, err)
	}

	return nil
}

// WriteLBConfig writes the load balancer config of the instance into its
// host-side mount directory.
func (a *Adapter) WriteLBConfig(ctx context.Context, name, config string) error {
	if err := a.do(ctx, http.MethodPut, "/v1/instances/"+name+"/lb-config", limactl.LBConfigRequest{Config: config}, nil, http.StatusNoContent); err != nil {
		return fmt.Errorf("failed to write the load balancer config of lima instance %q: %w", name, err)
	}

	return nil
}

// GetStatus returns the instance status, including any operation in
// flight.
func (a *Adapter) GetStatus(ctx context.Context, name string) (*limactl.InstanceStatus, error) {
	var st limactl.InstanceStatus
	if err := a.do(ctx, http.MethodGet, "/v1/instances/"+name, nil, &st, http.StatusOK); err != nil {
		return nil, err
	}

	return &st, nil
}

// HostDefaults returns the Lima built-in defaults derived from the host.
func (a *Adapter) HostDefaults(ctx context.Context) (*limactl.HostDefaults, error) {
	var d limactl.HostDefaults
	if err := a.do(ctx, http.MethodGet, "/v1/host", nil, &d, http.StatusOK); err != nil {
		return nil, err
	}

	return &d, nil
}

// do performs a request against the agent; a 409 response maps to
// limactl.ErrBusy and a 404 response maps to limactl.ErrNotFound.
func (a *Adapter) do(ctx context.Context, method, path string, in, out any, want int) error {
	var body io.Reader

	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}

		body = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return err
	}

	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusConflict {
		return limactl.ErrBusy
	}

	if resp.StatusCode == http.StatusNotFound {
		return limactl.ErrNotFound
	}

	if resp.StatusCode != want {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("lima-agent %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
	}

	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}

	return nil
}
