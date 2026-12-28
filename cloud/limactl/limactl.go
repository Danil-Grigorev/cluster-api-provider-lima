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

// Package limactl defines the provider's contract for managing Lima instances: the Client interface and the wire-protocol types shared with the host-side limactl-agent (cmd/limactl-agent).
package limactl

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/lima-vm/lima/v2/pkg/limatype"
)

// ErrBusy is returned when an operation for this instance is still in progress; retry later.
var ErrBusy = errors.New("limactl-agent: operation in progress")

// ErrNotFound is returned when the instance does not exist on the host.
var ErrNotFound = errors.New("lima instance not found")

// DefaultSocketPath is the fixed Unix socket path limactl-agent serves.
const DefaultSocketPath = "/tmp/lima-agent/agent.sock"

// VZNATNetworkName is the name Lima gives the vzNAT network on macOS VZ instances.
const VZNATNetworkName = "vzNAT"

// SharedNetworkName is the Lima managed network attached to the load
// balancer on non-vz hosts for host access; it needs the privileged
// helper set up on the host.
const SharedNetworkName = "shared"

// UserV2NetworkName is Lima's built-in rootless managed network.
const UserV2NetworkName = "user-v2"

// LBConfigDir is the host-side directory holding the named instance's load
// balancer config.
const LBConfigDir = "/tmp/capl"

// LBConfigFile is the load balancer config file name within LBConfigDir.
const LBConfigFile = "haproxy.cfg"

// LBMountPoint returns the guest-side directory where the load balancer config
// lives inside the instance.
func LBMountPoint() string {
	return "/etc/" + filepath.Base(LBConfigDir)
}

// IsRunning reports whether the Lima instance is in the Running state.
func IsRunning(i *limatype.Instance) bool {
	return i != nil && i.Status == limatype.StatusRunning
}

// Client manages Lima instances through the host-side limactl-agent.
//
// Start and Delete are asynchronous: they return ErrBusy if an operation is already in flight, and progress is observed with GetStatus.
type Client interface {
	// GetStatus returns the instance status or nil when the instance is not on the host.
	GetStatus(ctx context.Context, name string) (*InstanceStatus, error)
	// Start asynchronously creates the named instance from req and boots it.
	Start(ctx context.Context, name string, req StartRequest) error
	// Prepare asynchronously creates the named instance from req, fills
	// the host-side download cache from its template, and deletes the
	// instance again without booting it.
	Prepare(ctx context.Context, name string, req StartRequest) error
	// Delete asynchronously stops and removes the named instance.
	Delete(ctx context.Context, name string) error
	// WriteLBConfig updates the load balancer config for the LB VM instance.
	WriteLBConfig(ctx context.Context, name, config string) error
	// HostDefaults returns the Lima built-in defaults derived from the host.
	HostDefaults(ctx context.Context) (*HostDefaults, error)
}
