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
	"encoding/json"
	"time"
)

// Shared types for the lima-agent wire protocol (cmd/lima-agent) and its
// clients (cloud/limactl/adapter). The agent executes operations against
// the host; these structures keep both sides in agreement.

// Operation states reported by lima-agent.
const (
	OperationRunning   = "Running"
	OperationSucceeded = "Succeeded"
	OperationFailed    = "Failed"
)

// Operation is a host-side limactl operation tracked by lima-agent. At
// most one operation runs per instance at a time.
type Operation struct {
	Action    string     `json:"action"` // start | stop | delete
	State     string     `json:"state"`  // Running | Succeeded | Failed
	Error     string     `json:"error,omitempty"`
	Output    string     `json:"output,omitempty"` // tail of limactl output
	StartedAt time.Time  `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
}

// Failed reports whether the operation settled with an error.
func (o *Operation) Failed() bool {
	return o != nil && o.State == OperationFailed
}

// StartRequest is the body of POST /v1/instances/{name}/start.
// Memory and Disk are in GiB, matching "limactl start --memory/--disk".
type StartRequest struct {
	// Template is the Lima template used when the instance does not
	// exist yet; ignored when starting an existing instance.
	Template string `json:"template,omitempty"`
	// CPUs, Memory and Disk override the template defaults. Zero means
	// "use the template default".
	CPUs   int32   `json:"cpus,omitempty"`
	Memory float32 `json:"memory,omitempty"` // GiB
	Disk   float32 `json:"disk,omitempty"`   // GiB
}

// StopRequest is the body of POST /v1/instances/{name}/stop.
type StopRequest struct {
	Force bool `json:"force,omitempty"`
}

// InstanceStatus is the response of GET /v1/instances/{name}.
type InstanceStatus struct {
	Name string `json:"name"`
	// Exists is false when the instance is not present on the host.
	Exists bool `json:"exists"`
	// Instance is the raw "limactl list --json" record for the instance,
	// forwarded verbatim so clients see every field limactl reports. Use
	// LimaInstance to decode the subset this package models.
	Instance  json.RawMessage `json:"instance,omitempty"`
	Operation *Operation      `json:"operation,omitempty"`
}

// LimaInstance decodes the raw instance record into an Instance. It
// returns (nil, nil) when the instance does not exist.
func (s InstanceStatus) LimaInstance() (*Instance, error) {
	if !s.Exists || len(s.Instance) == 0 {
		return nil, nil
	}
	var instance Instance
	if err := json.Unmarshal(s.Instance, &instance); err != nil {
		return nil, err
	}
	return &instance, nil
}

// OperationFailed reports whether the last operation settled with an
// error.
func (s InstanceStatus) OperationFailed() bool {
	return s.Operation != nil && s.Operation.Failed()
}

// OperationErrorMessage returns the error reported by the failed
// operation, or "" when there is no failed operation.
func (s InstanceStatus) OperationErrorMessage() string {
	if s.OperationFailed() {
		return s.Operation.Error
	}
	return ""
}

// VersionResponse is the response of GET /version.
type VersionResponse struct {
	Version string `json:"version"`
}

// ErrorResponse is the body of error responses.
type ErrorResponse struct {
	Error string `json:"error"`
}
