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

// Package limactl defines the provider's contract for managing Lima
// instances: the Client interface, the Instance/StartOptions types, and
// the wire-protocol types shared with the host-side lima-agent
// (cmd/lima-agent).
//
// Lima has no daemon or API of its own; the lima-agent fills that role,
// the same way the Docker daemon does for CAPD. The only production
// implementation of Client is cloud/limactl/adapter, which talks to the
// agent over a Unix socket or HTTP. The manager never invokes limactl
// directly.
package limactl

import (
	"context"
	"errors"
)

// ErrInstanceNotFound is returned when the requested Lima instance does
// not exist.
var ErrInstanceNotFound = errors.New("lima instance not found")

// ErrBusy means an operation for this instance is still running on the
// host; the caller should retry later.
var ErrBusy = errors.New("lima-agent: operation in progress")

// Instance is a Lima instance as reported by "limactl list".
type Instance struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	CPUs   int    `json:"cpus"`
	// Memory and Disk are reported by limactl in bytes.
	Memory int64  `json:"memory"`
	Disk   int64  `json:"disk"`
	VmType string `json:"vmType"`
	Arch   string `json:"arch"`
}

// IsRunning reports whether the instance is currently running.
func (i Instance) IsRunning() bool {
	return i.Status == "Running"
}

// StartOptions are the options used to create and start a Lima instance.
type StartOptions struct {
	// Name is the Lima instance name.
	Name string
	// Image is the instance template, file or URL to start from.
	Image string
	// CPUs is the number of CPU cores. 0 means "use the template default".
	CPUs int32
	// MemoryGiB is the memory size in GiB. 0 means "use the template default".
	MemoryGiB float32
	// DiskGiB is the disk size in GiB. 0 means "use the template default".
	DiskGiB float32
	// Args are extra arguments for "limactl start". Note: the lima-agent
	// does not forward arbitrary arguments (security), so this is ignored
	// in adapter mode.
	Args []string
}

// Client is the interface used by the provider to manage Lima instances.
// The only production implementation is cloud/limactl/adapter, which
// routes requests to a host-side lima-agent.
//
// Start, Stop and Delete issue an operation on the host and return
// immediately; they do not wait for it to finish. If another operation
// is already in flight for the instance, they return ErrBusy and the
// caller is expected to requeue and retry. Callers observe progress
// with Get/GetStatus.
type Client interface {
	// Version returns the limactl version string.
	Version(ctx context.Context) (string, error)
	// List returns all Lima instances.
	List(ctx context.Context) ([]Instance, error)
	// Get returns a single Lima instance, or ErrInstanceNotFound.
	Get(ctx context.Context, name string) (*Instance, error)
	// GetStatus returns the full instance status, including any operation
	// in flight. Status.Exists is false when the instance is not present
	// on the host.
	GetStatus(ctx context.Context, name string) (*InstanceStatus, error)
	// Start creates (if needed) and starts a Lima instance.
	Start(ctx context.Context, opts StartOptions) error
	// Stop stops a running Lima instance.
	Stop(ctx context.Context, name string, force bool) error
	// Delete removes a Lima instance.
	Delete(ctx context.Context, name string, force bool) error
}
