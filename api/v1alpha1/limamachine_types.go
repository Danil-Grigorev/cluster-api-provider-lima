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
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// Condition types and reasons reported on LimaMachine.
const (
	// ReadyCondition reports whether the Lima instance is running and reachable.
	ReadyCondition = "Ready"

	// ReasonRunning reports the Ready condition as True: the instance is running.
	ReasonRunning = "Running"

	// ReasonCreating reports the Ready condition as False while the instance is being created.
	ReasonCreating = "Creating"

	// ReasonNotRunning reports the Ready condition as False because the instance exists but is not running.
	ReasonNotRunning = "NotRunning"

	// ReasonOperationFailed reports the Ready condition as False because the last operation failed.
	ReasonOperationFailed = "OperationFailed"

	// ReasonWaitingForControlPlaneInitialized reports the Ready condition as False until the control plane is initialized.
	ReasonWaitingForControlPlaneInitialized = "WaitingForControlPlaneInitialized"

	// ReasonWaitingForBootstrapData reports the Ready condition as False because the bootstrap data is not set yet.
	ReasonWaitingForBootstrapData = "WaitingForBootstrapData"

	// ReasonTemplateNotCached reports the Ready condition as False because the referenced LimaVMTemplate is not cached.
	ReasonTemplateNotCached = "TemplateNotCached"

	// ReasonWaitingForAddresses reports the Ready condition as False because the instance has no address yet.
	ReasonWaitingForAddresses = "WaitingForAddresses"
)

// LimaMachineSpec defines the desired state of a LimaMachine.
type LimaMachineSpec struct {
	// Image is the Lima template locator: a built-in name, a file path or a URL. Mutually exclusive with TemplateRef.
	// +optional
	// +kubebuilder:default:=default
	Image string `json:"image,omitempty"`

	// TemplateRef references a LimaVMTemplate carrying the declarative Lima template. Mutually exclusive with a non-default Image.
	// +optional
	TemplateRef *corev1.ObjectReference `json:"templateRef,omitempty"`

	// ProviderID is the provider ID of the Lima instance, "lima://<instance-name>".
	// +optional
	ProviderID string `json:"providerID,omitempty"`

	// Resources describes the resources allocated to the Lima instance.
	// +optional
	Resources LimaMachineResources `json:"resources,omitempty,omitzero"`
}

// LimaMachineResources defines the compute resources of a Lima instance.
type LimaMachineResources struct {
	// CPUs is the number of CPU cores assigned to the instance.
	// +optional
	// +kubebuilder:validation:Minimum:=1
	CPUs int64 `json:"cpus,omitempty,omitzero"`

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
	// Initialization contains the initialization attributes of the LimaMachine.
	// +optional
	Initialization LimaMachineInitializationStatus `json:"initialization,omitempty,omitzero"`

	// Conditions is the list of conditions observed on the LimaMachine.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// Addresses contains the addresses of the Lima instance.
	// +optional
	Addresses []clusterv1.MachineAddress `json:"addresses,omitempty"`
}

// LimaMachineInitializationStatus defines the initialization attributes of a LimaMachine.
type LimaMachineInitializationStatus struct {
	// Provisioned is true when the Lima instance is running and reachable.
	// +optional
	Provisioned *bool `json:"provisioned,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=limamachines,scope=Namespaced,shortName=lm
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="ProviderID",type=string,JSONPath=`.spec.providerID`,description="Provider ID"
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`,description="Ready"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=`.metadata.creationTimestamp`

// LimaMachine is the Schema for the limamachines API.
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

// GetConditions returns the conditions observed on the LimaMachine.
func (limamachine *LimaMachine) GetConditions() []metav1.Condition {
	return limamachine.Status.Conditions
}

// SetConditions sets the conditions on the LimaMachine.
func (limamachine *LimaMachine) SetConditions(conditions []metav1.Condition) {
	limamachine.Status.Conditions = conditions
}
