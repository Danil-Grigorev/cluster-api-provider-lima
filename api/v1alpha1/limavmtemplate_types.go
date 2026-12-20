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

import (
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// LimaVMTemplateSpec defines the declarative Lima template.
type LimaVMTemplateSpec struct {
	// Template is the declarative Lima instance template. It is
	// converted to a Lima template on the host and used to create
	// instances referencing this resource.
	Template LimaTemplate `json:"template"`

	// ParamMappings maps a param name to a path in the cluster's contract
	// objects, e.g. "cluster.name" or "controlPlane.spec.version".
	// +optional
	ParamMappings map[string]string `json:"paramMappings,omitempty"`
}

// LimaTemplate mirrors github.com/lima-vm/lima/v2/pkg/limatype.LimaYAML:
// the same field names and JSON tags as the Lima template YAML keys,
// restricted to what the provider mirrors and given kubebuilder
// validation. Fields not mirrored here can be added to the mirror
// on demand; the machine CR always carries the full template.
type LimaTemplate struct {
	// Base lists the template locators this template extends,
	// e.g. "template:ubuntu-24.04" or a URL.
	// +optional
	// +kubebuilder:validation:MinItems=1
	Base []string `json:"base,omitempty"`

	// VMType is the virtualization backend.
	// +optional
	// +kubebuilder:validation:Enum:=qemu;vz
	VMType *string `json:"vmType,omitempty"`

	// Arch is the guest architecture.
	// +optional
	// +kubebuilder:validation:Enum:=x86_64;aarch64
	Arch *string `json:"arch,omitempty"`

	// CPUs is the number of CPU cores.
	// +optional
	// +kubebuilder:validation:Minimum:=1
	CPUs int64 `json:"cpus,omitempty,omitzero"`

	// Memory is the amount of memory, e.g. "16GiB".
	// +optional
	Memory *resource.Quantity `json:"memory,omitempty"`

	// Disk is the disk size, e.g. "100GiB".
	// +optional
	Disk *resource.Quantity `json:"disk,omitempty"`

	// Mounts lists the guest mounts.
	// +optional
	Mounts []LimaMount `json:"mounts,omitempty"`

	// MountInotify enables inotify-based propagation of host-side
	// changes to guest mounts.
	// +optional
	MountInotify *bool `json:"mountInotify,omitempty"`

	// Provision lists the provisioning steps.
	// +optional
	Provision []LimaProvision `json:"provision,omitempty"`

	// Env is extra environment variables for the guest.
	// +optional
	Env map[string]string `json:"env,omitempty"`

	// Containerd configures the container runtime shipped with Lima.
	// +optional
	Containerd *LimaContainerd `json:"containerd,omitempty"`

	// Probes are readiness probes evaluated when the instance starts.
	// +optional
	Probes []LimaProbe `json:"probes,omitempty"`
}

// LimaContainerd mirrors github.com/lima-vm/lima/v2/pkg/limatype.Containerd.
type LimaContainerd struct {
	// System is whether the container runtime runs as a system service.
	// +optional
	System *bool `json:"system,omitempty"`

	// User is whether the container runtime is installed for the default user.
	// +optional
	User *bool `json:"user,omitempty"`
}

// LimaProbe mirrors github.com/lima-vm/lima/v2/pkg/limatype.Probe.
type LimaProbe struct {
	// Mode is the probe mode; defaults to "readiness".
	// +optional
	// +kubebuilder:validation:Enum:=readiness
	Mode string `json:"mode,omitempty"`

	// Description is a human-readable description of the probe.
	// +optional
	Description string `json:"description,omitempty"`

	// Script is the shell script to run; required for readiness probes.
	// +optional
	Script *string `json:"script,omitempty"`

	// Hint is printed when the probe fails.
	// +optional
	Hint string `json:"hint,omitempty"`
}

// LimaMount mirrors github.com/lima-vm/lima/v2/pkg/limatype.Mount.
type LimaMount struct {
	// Location is the host path to mount.
	// +kubebuilder:validation:MinLength=1
	Location string `json:"location"`

	// MountPoint is the guest path to mount to; defaults to Location.
	// +optional
	MountPoint *string `json:"mountPoint,omitempty"`

	// Writable is whether the mount is writable; defaults to true.
	// +optional
	Writable *bool `json:"writable,omitempty"`

	// NineP configures the 9p filesystem options for the mount.
	// +optional
	NineP *LimaNineP `json:"9p,omitempty"`
}

// LimaNineP mirrors github.com/lima-vm/lima/v2/pkg/limatype.NineP.
type LimaNineP struct {
	// Cache is the 9p cache mode; "none" keeps host-side writes visible to the guest.
	// +optional
	Cache *string `json:"cache,omitempty"`
}

// LimaProvision mirrors github.com/lima-vm/lima/v2/pkg/limatype.Provision.
type LimaProvision struct {
	// Mode is the provisioning mode.
	// +optional
	// +kubebuilder:validation:Enum:=system;user;boot;dependency;data
	Mode string `json:"mode,omitempty"`

	// Path is the guest path to write to; required in "data" mode.
	// +optional
	Path *string `json:"path,omitempty"`

	// Content is the file content; required in "data" mode.
	// +optional
	Content *string `json:"content,omitempty"`

	// Owner is the chown owner string, e.g. "root:root"; defaults to "root:root".
	// +optional
	Owner *string `json:"owner,omitempty"`

	// Permissions is the file mode, e.g. "0644".
	// +optional
	Permissions *string `json:"permissions,omitempty"`

	// Script is the shell script to run; required in "system" mode.
	// +optional
	Script *string `json:"script,omitempty"`
}

// Condition reasons reported on LimaVMTemplate.
const (
	// ReasonPreparing reports the Ready condition as False while the
	// base image cache is being prepared on the host.
	ReasonPreparing = "Preparing"

	// ReasonCached reports the Ready condition as True: the template's
	// base images are cached on the host and instances can be created
	// from it without downloading anything.
	ReasonCached = "Cached"

	// ReasonTemplateOperationFailed reports the Ready condition as
	// False because the host-side cache preparation failed; the
	// condition message carries the reported error.
	ReasonTemplateOperationFailed = "OperationFailed"
)

// LimaVMTemplateStatus defines the observed state of LimaVMTemplate.
type LimaVMTemplateStatus struct {
	// Conditions is the list of conditions observed on the LimaVMTemplate.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=limavmtemplates,scope=Namespaced,shortName=lvmtemplate
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=`.metadata.creationTimestamp`

// LimaVMTemplate is the Schema for the limavmtemplates API: a reusable,
// declarative Lima instance template referenced by LimaMachine and
// LimaMachineTemplate.
type LimaVMTemplate struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec LimaVMTemplateSpec `json:"spec,omitempty"`

	Status LimaVMTemplateStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=limavmtemplates,scope=Namespaced

// LimaVMTemplateList contains a list of LimaVMTemplate.
type LimaVMTemplateList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []LimaVMTemplate `json:"items"`
}

// GetConditions returns the list of conditions observed on the
// LimaVMTemplate. It implements the conditions.Getter interface of
// sigs.k8s.io/cluster-api/util/conditions.
func (limavmtemplate *LimaVMTemplate) GetConditions() []metav1.Condition {
	return limavmtemplate.Status.Conditions
}

// SetConditions sets the conditions on the LimaVMTemplate. It implements
// the conditions.Setter interface of
// sigs.k8s.io/cluster-api/util/conditions.
func (limavmtemplate *LimaVMTemplate) SetConditions(conditions []metav1.Condition) {
	limavmtemplate.Status.Conditions = conditions
}
