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

package v1beta1

import (
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// LimaMachineSpec defines the desired state of a Lima instance backing a
// CAPI Machine. It mirrors the way CAPD configures containers per machine.
type LimaMachineSpec struct {
	// Image is the Lima instance template to start the instance from.
	// It can be a built-in template name (e.g. "default", "debian",
	// "fedora"), a path to a Lima yaml file or a URL, as accepted by
	// "limactl start".
	// Defaults to "default" (Ubuntu).
	// +optional
	// +kubebuilder:default:=default
	Image string `json:"image,omitempty"`

	// Resources describes the resources allocated to the Lima instance.
	// +optional
	Resources LimaMachineResources `json:"resources,omitempty"`

	// Args are additional arguments passed verbatim to "limactl start".
	// +optional
	// +kubebuilder:validation:MaxItems:=32
	Args []string `json:"args,omitempty"`
}

// LimaMachineResources defines the compute resources of a Lima instance.
type LimaMachineResources struct {
	// CPUs is the number of CPU cores assigned to the instance.
	// +optional
	// +kubebuilder:default:=2
	// +kubebuilder:validation:Minimum:=1
	CPUs int32 `json:"cpus,omitempty"`

	// Memory is the amount of memory assigned to the instance, e.g. "4Gi".
	// +optional
	// +kubebuilder:default:="4Gi"
	Memory *resource.Quantity `json:"memory,omitempty"`

	// Disk is the disk size assigned to the instance, e.g. "10Gi".
	// +optional
	// +kubebuilder:default:="10Gi"
	Disk *resource.Quantity `json:"disk,omitempty"`
}

// LimaMachineStatus defines the observed state of LimaMachine.
type LimaMachineStatus struct {
	// ProviderID is the provider ID of the Lima instance, in the format
	// "lima://<instance-name>". It is set by the provider once the
	// instance has been created.
	// +optional
	ProviderID *string `json:"providerID,omitempty"`

	// Ready is true when the Lima instance is running and reachable.
	// +optional
	Ready bool `json:"ready,omitempty"`

	// FailureMessage will be set in the event that there is a terminal
	// problem reconciling the machine, and will be used in a
	// more verbose error message.
	// +optional
	FailureMessage *string `json:"failureMessage,omitempty"`

	// Conditions is the list of conditions observed on the LimaMachine.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=limamachines,scope=Namespaced,shortName=lm
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="ProviderID",type=string,JSONPath=`.status.providerID`,description="Provider ID"
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.ready`,description="Ready"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=`.metadata.creationTimestamp`

// LimaMachine is the Schema for the limamachines API. It represents a
// single Lima VM provisioned through limactl.
type LimaMachine struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   LimaMachineSpec   `json:"spec,omitempty"`
	Status LimaMachineStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=limamachines,scope=Namespaced

// LimaMachineList contains a list of LimaMachine.
type LimaMachineList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []LimaMachine `json:"items"`
}

func init() {
	SchemeBuilder.Register(&LimaMachine{}, &LimaMachineList{})
}
