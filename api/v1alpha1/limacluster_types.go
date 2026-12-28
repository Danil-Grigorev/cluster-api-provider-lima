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
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// LimaCluster is the Schema for the limaclusters API, a minimal
// infrastructure cluster object.
//
// +kubebuilder:object:root=true
// +kubebuilder:resource:path=limaclusters,scope=Namespaced,shortName=lcl
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=`.metadata.labels.cluster\.x-k8s\.io/cluster-name`,description="Cluster"
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`,description="Ready"
type LimaCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   LimaClusterSpec   `json:"spec,omitempty"`
	Status LimaClusterStatus `json:"status,omitempty"`
}

// LimaClusterSpec defines the desired state of LimaCluster.
type LimaClusterSpec struct {
	// ControlPlaneEndpoint is the endpoint used to communicate with
	// the control plane. The core Cluster controller sets it up
	// to Cluster.spec.controlPlaneEndpoint, if it is unset.
	// +optional
	ControlPlaneEndpoint clusterv1.APIEndpoint `json:"controlPlaneEndpoint,omitempty,omitzero"`

	// VMType is the virtualization backend of the cluster's load
	// balancer instance; defaults to the host's default.
	// +optional
	// +kubebuilder:validation:Enum:=qemu;vz
	VMType *string `json:"vmType,omitempty"`
}

// LimaClusterStatus defines the observed state of LimaCluster.
type LimaClusterStatus struct {
	// Initialization contains attributes describing the initialization
	// of the LimaCluster.
	// +optional
	Initialization LimaClusterInitializationStatus `json:"initialization,omitempty,omitzero"`

	// LoadBalancerAddress is the host-routable address of the load
	// balancer instance, resolved from its Lima network leases. The
	// controller's CONNECT proxy dials it for the cluster's endpoint.
	// +optional
	LoadBalancerAddress string `json:"loadBalancerAddress,omitempty"`

	// Conditions is the list of conditions observed on the LimaCluster.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// LimaClusterInitializationStatus defines the initialization attributes
// of a LimaCluster.
type LimaClusterInitializationStatus struct {
	// Provisioned is true when the LimaCluster has been provisioned.
	// +optional
	Provisioned *bool `json:"provisioned,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=limaclusters,scope=Namespaced

// LimaClusterList contains a list of LimaCluster.
type LimaClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []LimaCluster `json:"items"`
}

// GetConditions returns the list of conditions observed on the LimaCluster.
func (limacluster *LimaCluster) GetConditions() []metav1.Condition {
	return limacluster.Status.Conditions
}

// SetConditions sets the conditions on the LimaCluster.
func (limacluster *LimaCluster) SetConditions(conditions []metav1.Condition) {
	limacluster.Status.Conditions = conditions
}
