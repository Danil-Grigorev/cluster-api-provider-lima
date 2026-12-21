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

package v1alpha1

// Architecture represents the CPU architecture of the node.
// +kubebuilder:validation:Enum=amd64;arm64
type Architecture string

const (
	ArchitectureAmd64 Architecture = "amd64"
	ArchitectureArm64 Architecture = "arm64"
)

// NodeInfo contains information about the node's architecture and
// operating system.
// +kubebuilder:validation:MinProperties=1
type NodeInfo struct {
	// Architecture is the CPU architecture of the node.
	// +optional
	Architecture Architecture `json:"architecture,omitempty"`

	// OperatingSystem is the operating system of the node, e.g. "linux".
	// +optional
	OperatingSystem string `json:"operatingSystem,omitempty"`
}
