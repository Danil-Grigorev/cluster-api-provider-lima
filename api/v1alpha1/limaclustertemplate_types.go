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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// LimaClusterTemplateSpec defines the desired state of LimaClusterTemplate.
type LimaClusterTemplateSpec struct {
	// Template is the resource that will be created from this template.
	Template LimaClusterTemplateResource `json:"template"`
}

// LimaClusterTemplateResource is the resource embedded in a
// LimaClusterTemplate.
type LimaClusterTemplateResource struct {
	// Standard object's metadata.
	// +optional
	ObjectMeta metav1.ObjectMeta `json:"metadata,omitempty,omitzero"`

	// Spec is the cluster specification used to provision the cluster's
	// infrastructure.
	Spec LimaClusterSpec `json:"spec"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=limaclustertemplates,scope=Namespaced,shortName=lct,categories=cluster-api
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=`.metadata.creationTimestamp`

// LimaClusterTemplate is the Schema for the limaclustertemplates API.
type LimaClusterTemplate struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec LimaClusterTemplateSpec `json:"spec,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=limaclustertemplates,scope=Namespaced

// LimaClusterTemplateList contains a list of LimaClusterTemplate.
type LimaClusterTemplateList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []LimaClusterTemplate `json:"items"`
}
