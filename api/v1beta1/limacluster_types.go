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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// LimaCluster is the Schema for the limaclusters API.
// It is a minimal infrastructure cluster object, similar to the
// DockerCluster object in the Docker infrastructure provider.
//
// +kubebuilder:object:root=true
// +kubebuilder:resource:path=limaclusters,scope=Namespaced,shortName=lcl
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=`.metadata.labels.cluster\.x-k8s\.io/cluster-name`,description="Cluster"
type LimaCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   LimaClusterSpec   `json:"spec,omitempty"`
	Status LimaClusterStatus `json:"status,omitempty"`
}

// LimaClusterSpec defines the desired state of LimaCluster.
// Lima instances are configured per-machine; the cluster object itself
// carries no infrastructure configuration for now.
type LimaClusterSpec struct {
}

// LimaClusterStatus defines the observed state of LimaCluster.
type LimaClusterStatus struct {
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=limaclusters,scope=Namespaced

// LimaClusterList contains a list of LimaCluster.
type LimaClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []LimaCluster `json:"items"`
}

func init() {
	SchemeBuilder.Register(&LimaCluster{}, &LimaClusterList{})
}
