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

package limactl

import (
	"time"

	"github.com/lima-vm/lima/v2/pkg/limatype"
)

// Wire-protocol types shared by lima-agent (cmd/lima-agent) and its clients (cloud/limactl/adapter).

// Operation states reported by lima-agent.
const (
	OperationRunning   = "Running"
	OperationSucceeded = "Succeeded"
	OperationFailed    = "Failed"
)

// Operation is a host-side operation tracked by lima-agent.
type Operation struct {
	Action    string     `json:"action"` // start | prepare | restart | delete
	State     string     `json:"state"`  // Running | Succeeded | Failed
	Error     string     `json:"error,omitempty"`
	StartedAt time.Time  `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
}

// Failed reports whether the operation settled with an error.
func (o *Operation) Failed() bool {
	return o != nil && o.State == OperationFailed
}

// StartRequest is the body of POST /v1/instances/{name}/start.
type StartRequest struct {
	// Template is the Lima template locator to start from: a built-in
	// template name, a URL, or a file path. Mutually exclusive with
	// TemplateYAML.
	Template string `json:"template,omitempty"`

	// TemplateYAML is the full inline Lima template YAML, used as-is
	// for the instance's template. Mutually exclusive with Template.
	TemplateYAML string `json:"templateYaml,omitempty"`
	// CPUs is the number of guest CPUs; zero means "use the template default".
	CPUs int64 `json:"cpus,omitempty,omitzero"`
	// Memory is the guest memory in GiB; zero means "use the template default".
	Memory float32 `json:"memory,omitempty"`
	// Disk is the guest disk size in GiB; zero means "use the template default".
	Disk float32 `json:"disk,omitempty"`

	// Networks declares the Lima networks to attach the instance to.
	Networks []limatype.Network `json:"networks,omitempty"`
	// Provision is appended to the template's provision entries and
	// baked into the instance's config drive at creation time.
	Provision []Provision `json:"provision,omitempty"`

	// Flavor selects the guest provisioning profile applied at creation.
	// The zero value means no extra provisioning.
	Flavor Flavor `json:"flavor,omitempty"`
}

// Flavor selects the guest provisioning profile applied at
// instance creation. The zero value applies no extra provisioning.
type Flavor string

const (
	// FlavorDefault is the plain guest with no extra provisioning.
	FlavorDefault Flavor = ""
	// FlavorLB provisions the guest as the cluster load balancer.
	FlavorLB Flavor = "LB"
)

// Provision declares guest-side work baked into the instance's config drive:
// either a file written to path ("data" mode) or a shell script to run ("system" mode).
type Provision struct {
	// Mode is the provision mode; "data" or "system".
	Mode string `json:"mode"`
	// Path is the absolute guest path to write to; required in "data" mode.
	Path string `json:"path,omitempty"`
	// Content is the file content; required in "data" mode.
	Content string `json:"content,omitempty"`
	// Owner is the chown owner string, e.g. "root:root"; defaults to "root:root".
	Owner string `json:"owner,omitempty"`
	// Permissions is the file mode, e.g. "0644".
	Permissions string `json:"permissions,omitempty"`
	// Script is the shell script to run; required in "system" mode.
	Script string `json:"script,omitempty"`
}

// InstanceStatus is the response of GET /v1/instances/{name}.
type InstanceStatus struct {
	// Instance is the Lima instance observed on the host.
	Instance *limatype.Instance `json:"instance,omitempty"`

	// Operation is the most recent start or delete operation issued for
	// the instance, which runs asynchronously.
	Operation *Operation `json:"operation,omitempty"`

	// NetworkIPs maps the name of each Lima network the instance is
	// attached to the IP leased to it on that network.
	NetworkIPs map[string]string `json:"networkIPs,omitempty"`

	// HostVMType is the VM type Lima picks by default on the host.
	HostVMType string `json:"hostVMType"`
}

// HostDefaults is the response of GET /v1/host: the Lima built-in
// defaults derived from the host, used when a template leaves a
// resource or the architecture unset.
type HostDefaults struct {
	// CPUs is Lima's default CPU count: min(host CPUs, 4).
	CPUs int64 `json:"cpus"`
	// MemoryBytes is Lima's default memory in bytes: min(half the host
	// memory, 4GiB).
	MemoryBytes int64 `json:"memoryBytes"`
	// Arch is the host architecture, e.g. "arm64" or "amd64".
	Arch string `json:"arch"`
	// OS is the host operating system, e.g. "darwin" or "linux".
	OS string `json:"os"`
}

// OperationFailed reports whether the last operation settled with an error.
func (s InstanceStatus) OperationFailed() bool {
	return s.Operation != nil && s.Operation.Failed()
}

// OperationInProgress reports whether an operation is currently in flight.
func (s InstanceStatus) OperationInProgress() bool {
	return s.Operation != nil && s.Operation.State == OperationRunning
}

// OperationErrorMessage returns the failed operation's error.
func (s InstanceStatus) OperationErrorMessage() string {
	return s.Operation.Error
}

// ErrorResponse is the body of lima-agent error responses.
type ErrorResponse struct {
	Error string `json:"error"`
}

// LBConfigRequest is the body of PUT /v1/instances/{name}/lb-config.
type LBConfigRequest struct {
	// Config is the full load balancer config, written to the instance's host-side config directory as-is.
	Config string `json:"config"`
}

// RestartRequest is the body of POST /v1/instances/{name}/restart.
type RestartRequest struct {
	// Networks replaces the instance's Lima network attachments.
	Networks []limatype.Network `json:"networks"`
}
