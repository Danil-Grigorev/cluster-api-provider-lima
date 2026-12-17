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
	// ReadyCondition reports whether the Lima instance is running and
	// reachable. It uses the same type as the CAPI Ready condition so
	// that the core Machine controller can mirror it onto the Machine.
	ReadyCondition = "Ready"

	// ReasonRunning reports the Ready condition as True: the Lima
	// instance is running.
	ReasonRunning = "Running"

	// ReasonCreating reports the Ready condition as False while the
	// Lima instance is being created or started: a host-side operation
	// is in flight and the instance is not ready yet.
	ReasonCreating = "Creating"

	// ReasonNotRunning reports the Ready condition as False because the
	// Lima instance exists but is not running.
	ReasonNotRunning = "NotRunning"

	// ReasonOperationFailed reports the Ready condition as False because
	// the last host-side operation failed; the condition message carries
	// the reported error.
	ReasonOperationFailed = "OperationFailed"

	// ReasonWaitingForControlPlaneInitialized reports the Ready condition
	// as False while the control plane is not initialized yet and the
	// bootstrap data is not available.
	ReasonWaitingForControlPlaneInitialized = "WaitingForControlPlaneInitialized"

	// ReasonWaitingForBootstrapData reports the Ready condition as False
	// because the bootstrap provider controller has not set the bootstrap
	// data yet.
	ReasonWaitingForBootstrapData = "WaitingForBootstrapData"

	// ReasonTemplateNotCached reports the Ready condition as False
	// because the referenced LimaVMTemplate has not been cached on the
	// host yet; instance creation waits for its Ready condition.
	ReasonTemplateNotCached = "TemplateNotCached"

	// ReasonWaitingForAddresses reports the Ready condition as False
	// because the running instance has not leased a network address yet.
	ReasonWaitingForAddresses = "WaitingForAddresses"

	// NetworkReadyCondition reports whether the Lima instance is attached
	// to the user-v2 network, where Lima guest DNS resolves and cluster
	// members can reach each other.
	NetworkReadyCondition = "NetworkReady"

	// ReasonNetworkReady reports the NetworkReady condition as True: the
	// instance holds a lease on the user-v2 network.
	ReasonNetworkReady = "NetworkReady"

	// ReasonWaitingNetwork reports the NetworkReady condition as False
	// while the running instance has not leased a user-v2 address yet.
	ReasonWaitingNetwork = "WaitingForNetwork"
)

// LimaMachineSpec defines the desired state of a LimaMachine.
type LimaMachineSpec struct {
	// Image is the Lima instance template locator to start the
	// instance from: a built-in template name (e.g. "default",
	// "debian"), a path to a Lima yaml file or a URL. Mutually
	// exclusive with TemplateRef.
	// +optional
	// +kubebuilder:default:=default
	Image string `json:"image,omitempty"`

	// TemplateRef references a LimaVMTemplate carrying the declarative
	// Lima instance template. It is converted to a Lima template on the
	// host and used to create the instance. Mutually exclusive with a
	// non-default Image.
	// +optional
	TemplateRef *corev1.ObjectReference `json:"templateRef,omitempty"`
	// ProviderID is the provider ID of the Lima instance, in the format
	// "lima://<instance-name>". It is set by the provider once the
	// instance has been created.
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
	// Initialization contains attributes describing the initialization
	// of the LimaMachine.
	// +optional
	Initialization LimaMachineInitializationStatus `json:"initialization,omitempty,omitzero"`

	// Conditions is the list of conditions observed on the LimaMachine.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// Addresses contains the addresses of the Lima instance, resolved
	// from the Lima networks it is attached to. The Machine controller
	// mirrors them onto the Machine status.
	// +optional
	Addresses []clusterv1.MachineAddress `json:"addresses,omitempty"`
}

// LimaMachineInitializationStatus defines the initialization attributes
// of a LimaMachine.
type LimaMachineInitializationStatus struct {
	// Provisioned is true when the Lima instance has been provisioned,
	// i.e. it is running and reachable.
	// +optional
	Provisioned *bool `json:"provisioned,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=limamachines,scope=Namespaced,shortName=lm
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="ProviderID",type=string,JSONPath=`.spec.providerID`,description="Provider ID"
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`,description="Ready"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=`.metadata.creationTimestamp`

// LimaMachine is the Schema for the limamachines API: a single Lima VM
// provisioned by the provider.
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

// GetConditions returns the list of conditions observed on the
// LimaMachine. It implements the conditions.Getter interface of
// sigs.k8s.io/cluster-api/util/conditions.
func (limamachine *LimaMachine) GetConditions() []metav1.Condition {
	return limamachine.Status.Conditions
}

// SetConditions sets the conditions on the LimaMachine. It implements
// the conditions.Setter interface of sigs.k8s.io/cluster-api/util/conditions.
func (limamachine *LimaMachine) SetConditions(conditions []metav1.Condition) {
	limamachine.Status.Conditions = conditions
}
