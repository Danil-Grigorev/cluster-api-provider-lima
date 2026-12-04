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
// the provider: it routes requests to the host-side lima-agent
// (cmd/lima-agent) over HTTP or a Unix socket.
//
// Lima has no daemon of its own; the agent fills that role, the same
// way the Docker daemon does for CAPD. The agent executes limactl on
// the host, so the manager itself never touches limactl:
//
//	// macOS / Docker Desktop:
//	limaClient := adapter.New("http://host.docker.internal:7788", token)
//	// Linux host, socket mounted into the pod:
//	limaClient := adapter.New("unix:///lima-agent/agent.sock", token)
//
// The agent executes operations asynchronously: Start, Stop and Delete
// issue the operation and return immediately (ErrBusy when another
// operation is in flight); callers observe progress with GetStatus and
// requeue until the operation settles.
package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

// nameRE is the instance name constraint enforced by lima-agent.
var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Adapter is a limactl.Client that talks to a host-side lima-agent.
type Adapter struct {
	base  string
	token string
	http  *http.Client
}

// Compile-time check.
var _ limactl.Client = &Adapter{}

// New returns an Adapter for the given endpoint ("http(s)://host:port" or
// "unix:///path/to.sock") and bearer token.
func New(endpoint, token string) *Adapter {
	a := &Adapter{
		// Tokens are often read from files and carry a trailing newline;
		// header values must not contain one.
		token: strings.TrimSpace(token),
		http:  &http.Client{Timeout: 30 * time.Second},
	}
	if path, ok := strings.CutPrefix(endpoint, "unix://"); ok {
		a.base = "http://lima-agent"
		a.http.Transport = &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", path)
			},
		}
	} else {
		a.base = strings.TrimRight(endpoint, "/")
	}
	return a
}

// ErrBusy is an alias of limactl.ErrBusy, kept for callers that import
// only the adapter package.
var ErrBusy = limactl.ErrBusy

// Version returns the limactl version as seen by the agent's host.
func (a *Adapter) Version(ctx context.Context) (string, error) {
	var out struct {
		Version string `json:"version"`
	}
	if err := a.do(ctx, http.MethodGet, "/version", nil, &out, http.StatusOK); err != nil {
		return "", err
	}
	return out.Version, nil
}

// List returns all Lima instances on the host.
func (a *Adapter) List(ctx context.Context) ([]limactl.Instance, error) {
	var out []limactl.Instance
	if err := a.do(ctx, http.MethodGet, "/v1/instances", nil, &out, http.StatusOK); err != nil {
		return nil, err
	}
	return out, nil
}

// Get returns a single Lima instance, or limactl.ErrInstanceNotFound.
func (a *Adapter) Get(ctx context.Context, name string) (*limactl.Instance, error) {
	st, err := a.GetStatus(ctx, name)
	if err != nil {
		return nil, err
	}
	instance, err := st.LimaInstance()
	if err != nil {
		return nil, err
	}
	if !st.Exists || instance == nil {
		return nil, fmt.Errorf("%w: %q", limactl.ErrInstanceNotFound, name)
	}
	return instance, nil
}

// Start creates (if needed) and starts a Lima instance on the host. It
// returns as soon as the operation is accepted; the caller observes
// progress with GetStatus. ErrBusy is returned if another operation is
// already running for the instance.
func (a *Adapter) Start(ctx context.Context, opts limactl.StartOptions) error {
	if !nameRE.MatchString(opts.Name) {
		return fmt.Errorf("invalid Lima instance name %q: must match %s", opts.Name, nameRE)
	}
	body := limactl.StartRequest{Template: opts.Image}
	if opts.CPUs > 0 {
		body.CPUs = opts.CPUs
	}
	if opts.MemoryGiB > 0 {
		body.Memory = opts.MemoryGiB
	}
	if opts.DiskGiB > 0 {
		body.Disk = opts.DiskGiB
	}
	if err := a.do(ctx, http.MethodPost, "/v1/instances/"+opts.Name+"/start", body, nil, http.StatusAccepted); err != nil {
		if errors.Is(err, ErrBusy) {
			return err
		}
		return fmt.Errorf("failed to start lima instance %q: %w", opts.Name, err)
	}
	return nil
}

// Stop stops a Lima instance on the host. It returns as soon as the
// operation is accepted; ErrBusy if another operation is in flight.
func (a *Adapter) Stop(ctx context.Context, name string, force bool) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("invalid Lima instance name %q: must match %s", name, nameRE)
	}
	body := limactl.StopRequest{Force: force}
	if err := a.do(ctx, http.MethodPost, "/v1/instances/"+name+"/stop", body, nil, http.StatusAccepted); err != nil {
		if errors.Is(err, ErrBusy) {
			return err
		}
		return fmt.Errorf("failed to stop lima instance %q: %w", name, err)
	}
	return nil
}

// Delete removes a Lima instance from the host. It returns as soon as the
// operation is accepted; ErrBusy if another operation is in flight.
func (a *Adapter) Delete(ctx context.Context, name string, _ bool) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("invalid Lima instance name %q: must match %s", name, nameRE)
	}
	if err := a.do(ctx, http.MethodDelete, "/v1/instances/"+name, nil, nil, http.StatusAccepted); err != nil {
		if errors.Is(err, ErrBusy) {
			return err
		}
		return fmt.Errorf("failed to delete lima instance %q: %w", name, err)
	}
	return nil
}

// GetStatus fetches the full instance status, including any operation
// in flight.
func (a *Adapter) GetStatus(ctx context.Context, name string) (*limactl.InstanceStatus, error) {
	var st limactl.InstanceStatus
	if err := a.do(ctx, http.MethodGet, "/v1/instances/"+name, nil, &st, http.StatusOK); err != nil {
		return nil, err
	}
	return &st, nil
}

// do performs a request against the agent, accepting any of the given
// success status codes. A 409 response is mapped to ErrBusy.
func (a *Adapter) do(ctx context.Context, method, path string, in any, out any, want ...int) error {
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
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusConflict {
		return ErrBusy
	}
	for _, code := range want {
		if resp.StatusCode == code {
			if out != nil {
				return json.NewDecoder(resp.Body).Decode(out)
			}
			return nil
		}
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return fmt.Errorf("lima-agent %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
}
