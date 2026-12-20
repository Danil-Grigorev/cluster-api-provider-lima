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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// LimaMachineTemplateSpec defines the desired state of LimaMachineTemplate.
type LimaMachineTemplateSpec struct {
	// Template is the resource that will be created from this template.
	Template LimaMachineTemplateResource `json:"template"`
}

// LimaMachineTemplateResource is the resource embedded in a
// LimaMachineTemplate.
type LimaMachineTemplateResource struct {
	// Standard object's metadata.
	// +optional
	ObjectMeta metav1.ObjectMeta `json:"metadata,omitempty,omitzero"`

	// Spec is the machine specification used to provision Lima instances.
	Spec LimaMachineSpec `json:"spec"`
}

// LimaMachineTemplateStatus defines the observed state of LimaMachineTemplate.
type LimaMachineTemplateStatus struct {
	// Capacity is the resource capacity of machines created from this
	// template. It is used for autoscaling from zero operations.
	// +optional
	Capacity corev1.ResourceList `json:"capacity,omitempty"`

	// NodeInfo describes the node architecture and operating system.
	// +optional
	NodeInfo NodeInfo `json:"nodeInfo,omitempty,omitzero"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=limamachinetemplates,scope=Namespaced,shortName=lmt
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=`.metadata.creationTimestamp`

// LimaMachineTemplate is the Schema for the limamachinetemplates API.
type LimaMachineTemplate struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   LimaMachineTemplateSpec   `json:"spec,omitempty"`
	Status LimaMachineTemplateStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=limamachinetemplates,scope=Namespaced

// LimaMachineTemplateList contains a list of LimaMachineTemplate.
type LimaMachineTemplateList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []LimaMachineTemplate `json:"items"`
}
