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

package controllers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/lima-vm/lima/v2/pkg/instance/hostname"
	"github.com/lima-vm/lima/v2/pkg/limatype"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/cluster-api/util/patch"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/internal/loadbalancer"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/cluster-api/util/finalizers"
	"sigs.k8s.io/cluster-api/util/paused"
)

// ClusterFinalizer keeps the LimaCluster until its host resources are gone.
const ClusterFinalizer = "limacluster.infrastructure.cluster.x-k8s.io"

// lbPort is the default control plane endpoint port.
const lbPort = 6443

// lbDiskGiB is the guest disk size of the load balancer instance in GiB;
// the ubuntu-lts base image defaults to 100GiB, which HAProxy does not need.
const lbDiskGiB = 5

// LimaClusterReconciler reconciles a LimaCluster object.
type LimaClusterReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	Lima   *LimaClient
	// AddressCache records the addresses the CONNECT proxy tunnels to.
	AddressCache *AddressCache
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limaclusters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limaclusters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limaclusters/finalizers,verbs=update
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limamachines,verbs=get;list;watch
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters;machines,verbs=get;list;watch

// Reconcile provisions the cluster's load balancer and publishes the control plane endpoint.
func (r *LimaClusterReconciler) Reconcile(ctx context.Context, limacluster *infrav1alpha1.LimaCluster) (res ctrl.Result, err error) {
	log := log.FromContext(ctx)

	helper, err := patch.NewHelper(limacluster, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}

	defer func() {
		if err != nil {
			setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
		}

		patchErr := helper.Patch(ctx, limacluster, patch.WithOwnedConditions{
			Conditions: []string{infrav1alpha1.ReadyCondition},
		})
		if patchErr != nil {
			err = errors.Join(err, patchErr)
		}
	}()

	// Fetch the Cluster.
	cluster, err := util.GetClusterFromMetadata(ctx, r.Client, limacluster.ObjectMeta)
	if errors.Is(err, util.ErrNoCluster) {
		if !limacluster.DeletionTimestamp.IsZero() {
			controllerutil.RemoveFinalizer(limacluster, ClusterFinalizer)
			return ctrl.Result{}, nil
		}

		log.Info("Waiting for the cluster label to be set on LimaCluster")

		return ctrl.Result{}, nil
	} else if err != nil {
		return ctrl.Result{}, err
	}

	if !limacluster.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, limacluster)
	}

	if finalizerAdded, err := finalizers.EnsureFinalizer(ctx, r.Client, limacluster, ClusterFinalizer); err != nil || finalizerAdded {
		return ctrl.Result{}, err
	}

	if isPaused, _, err := paused.EnsurePausedCondition(ctx, r.Client, cluster, limacluster); err != nil || isPaused {
		return ctrl.Result{}, err
	}

	lbName := LBInstanceName(limacluster)

	machines, err := r.clusterMachines(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}

	r.cacheMachineAddresses(machines)

	// Render the load balancer config from the cluster's machines.
	config, err := r.lbConfig(machines)
	if err != nil {
		return ctrl.Result{}, err
	}

	// Write the load balancer config to the instance's host-side mount directory.
	if err := r.Lima.WriteLBConfig(ctx, lbName, config); err != nil {
		return ctrl.Result{}, err
	}

	st, err := r.Lima.Status(ctx, lbName)
	if errors.Is(err, limactl.ErrBusy) {
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonCreating, fmt.Sprintf("Lima %q operation is in progress", st.Operation.Action))
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	} else if err != nil {
		return ctrl.Result{}, err
	}

	// Create the load balancer instance if it does not exist yet.
	if st.Instance == nil {
		return r.createInstance(ctx, limacluster, st.HostVMType)
	}

	if !limactl.IsRunning(st.Instance) {
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonNotRunning, fmt.Sprintf("Lima instance %q is not running (status: %s)", lbName, st.Instance.Status))
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}

	// Wait for the load balancer to hold an address on each of its networks.
	networks := lbNetworks(limacluster.Spec.VMType, st.HostVMType)
	for _, nw := range networks {
		name := cmp.Or(nw.Lima, limactl.VZNATNetworkName)
		if st.NetworkIPs[name] != "" {
			continue
		}

		log.Info("Load balancer has no address on one of its networks yet, requeuing", "instance", lbName, "network", name)
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonCreating, fmt.Sprintf("the load balancer instance %q holds no address on the %q network yet", lbName, name))

		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}

	if addr, ok := lbAddress(st.NetworkIPs); ok {
		limacluster.Status.LoadBalancerAddress = addr
		r.AddressCache.Set(hostname.FromInstName(lbName), addr)
	}

	if limacluster.Spec.ControlPlaneEndpoint.Host != "" && limacluster.Spec.ControlPlaneEndpoint.Port != 0 {
		setClusterReadyCondition(limacluster, metav1.ConditionTrue, infrav1alpha1.ReasonRunning, "The load balancer instance is running")
		return ctrl.Result{}, nil
	}

	// Publish the endpoint on the LimaCluster.
	publishControlPlaneEndpoint(limacluster, lbHostname(lbName))
	log.Info("Published the control plane endpoint", "host", limacluster.Spec.ControlPlaneEndpoint.Host, "port", limacluster.Spec.ControlPlaneEndpoint.Port)

	// The cluster is ready once the load balancer serves the endpoint.
	setClusterReadyCondition(limacluster, metav1.ConditionTrue, infrav1alpha1.ReasonRunning, "The load balancer instance is running")

	return ctrl.Result{}, nil
}

// createInstance provisions the load balancer instance backing the cluster.
func (r *LimaClusterReconciler) createInstance(ctx context.Context, limacluster *infrav1alpha1.LimaCluster, hostVMType string) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	lbName := LBInstanceName(limacluster)

	setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonCreating, "creating the load balancer instance")
	log.Info("Creating the load balancer instance", "instance", lbName)

	templateYAML, err := lbTemplateYAML(limacluster)
	if err != nil {
		return ctrl.Result{}, err
	}

	networks := lbNetworks(limacluster.Spec.VMType, hostVMType)

	if err := r.Lima.Start(ctx, lbName, limactl.StartRequest{
		TemplateYAML: string(templateYAML),
		Flavor:       limactl.FlavorLB,
		Disk:         lbDiskGiB,
		Networks:     networks,
		Provision:    []limactl.Provision{limactl.DNSProvision()},
	}); err != nil && !errors.Is(err, limactl.ErrBusy) {
		return ctrl.Result{}, err
	}

	return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
}

// LBInstanceName derives the load balancer instance name from the LimaCluster.
func LBInstanceName(limacluster *infrav1alpha1.LimaCluster) string {
	return limactl.SanitizeInstanceName(limacluster.Namespace, limacluster.Name+"-lb")
}

// clusterMachines lists the control plane machines of the cluster.
func (r *LimaClusterReconciler) clusterMachines(ctx context.Context, cluster *clusterv1.Cluster) (*infrav1alpha1.LimaMachineList, error) {
	machines := &infrav1alpha1.LimaMachineList{}
	if err := r.List(ctx, machines,
		client.InNamespace(cluster.Namespace),
		client.MatchingLabels{
			clusterv1.ClusterNameLabel:         cluster.Name,
			clusterv1.MachineControlPlaneLabel: "",
		},
	); err != nil {
		return nil, fmt.Errorf("failed to list the cluster machines: %w", err)
	}

	return machines, nil
}

// cacheMachineAddresses records the machine addresses the CONNECT proxy tunnels to.
func (r *LimaClusterReconciler) cacheMachineAddresses(machines *infrav1alpha1.LimaMachineList) {
	for _, machine := range machines.Items {
		for _, addr := range machine.Status.Addresses {
			if addr.Type == clusterv1.MachineInternalIP {
				r.AddressCache.Set(hostname.FromInstName(InstanceName(&machine)), addr.Address)
				break
			}
		}
	}
}

// lbConfig renders the HAProxy config fronting the cluster's kube-apiservers.
func (r *LimaClusterReconciler) lbConfig(machines *infrav1alpha1.LimaMachineList) (string, error) {
	backends := []lbBackend{}

	for _, limamachine := range machines.Items {
		for _, addr := range limamachine.Status.Addresses {
			if addr.Type != clusterv1.MachineInternalIP {
				continue
			}

			backends = append(backends, lbBackend{
				Name:    limamachine.Name,
				Address: addr.Address,
			})
		}
	}

	return renderHaproxyConfig(backends)
}

// lbBackend is one kube-apiserver backend of the load balancer.
type lbBackend struct {
	Name    string
	Address string
}

// renderHaproxyConfig renders the HAProxy config fronting the backends on :6443.
func renderHaproxyConfig(backends []lbBackend) (string, error) {
	data := &loadbalancer.ConfigData{
		FrontendControlPlanePort: strconv.Itoa(lbPort),
		BackendControlPlanePort:  strconv.Itoa(lbPort),
		BackendServers:           map[string]loadbalancer.BackendServer{},
	}
	for _, backend := range backends {
		data.BackendServers[backend.Name] = loadbalancer.BackendServer{
			Address: backend.Address,
			Weight:  1,
		}
	}

	return loadbalancer.Config(data, loadbalancer.DefaultTemplate)
}

// lbTemplateYAML renders the built-in load balancer instance template.
func lbTemplateYAML(limacluster *infrav1alpha1.LimaCluster) ([]byte, error) {
	return marshalLimaTemplate(&infrav1alpha1.LimaTemplate{
		Base:   []string{"template:_images/ubuntu-lts"},
		VMType: limacluster.Spec.VMType,
		Mounts: []infrav1alpha1.LimaMount{{
			Location:   filepath.Join(limactl.LBConfigDir, LBInstanceName(limacluster)),
			MountPoint: new(limactl.LBMountPoint()),
			Writable:   new(true),
			NineP:      &infrav1alpha1.LimaNineP{Cache: new("none")},
		}},
		MountInotify: new(true),
	}, nil)
}

// lbNetworks returns the Lima networks of the load balancer instance,
// resolving an unset vmType to hostVMType.
func lbNetworks(vmType *string, hostVMType string) []limatype.Network {
	effective := cmp.Or(vmType, new(hostVMType))

	networks := []limatype.Network{}
	if *effective != limatype.VZ {
		networks = append(networks, limatype.Network{Lima: limactl.SharedNetworkName})
	}

	networks = append(networks, limatype.Network{Lima: limactl.UserV2NetworkName})

	if *effective == limatype.VZ {
		networks = append(networks, limatype.Network{VZNAT: new(true)})
	}

	return networks
}

// lbAddress chooses a host-routable address for the load balancer from
// its network leases: the vzNAT address when present, else the first
// network in sorted order.
func lbAddress(ips map[string]string) (string, bool) {
	if ip, ok := ips[limactl.VZNATNetworkName]; ok {
		return ip, true
	}

	for _, name := range slices.Sorted(maps.Keys(ips)) {
		return ips[name], true
	}

	return "", false
}

// lbHostname returns the load balancer's guest DNS name.
func lbHostname(lbName string) string {
	return hostname.FromInstName(lbName) + ".local"
}

// publishControlPlaneEndpoint publishes the endpoint on the LimaCluster, keeping user-set values.
func publishControlPlaneEndpoint(limacluster *infrav1alpha1.LimaCluster, host string) {
	if limacluster.Spec.ControlPlaneEndpoint.Host == "" {
		limacluster.Spec.ControlPlaneEndpoint.Host = host
	}

	if limacluster.Spec.ControlPlaneEndpoint.Port == 0 {
		limacluster.Spec.ControlPlaneEndpoint.Port = lbPort
	}
}

// setClusterReadyCondition sets the Ready condition and mirrors it into Status.Initialization.Provisioned.
func setClusterReadyCondition(limacluster *infrav1alpha1.LimaCluster, status metav1.ConditionStatus, reason, message string) {
	conditions.Set(limacluster, metav1.Condition{
		Type:    infrav1alpha1.ReadyCondition,
		Status:  status,
		Reason:  reason,
		Message: message,
	})

	if status == metav1.ConditionTrue {
		limacluster.Status.Initialization.Provisioned = new(true)
	}
}

// reconcileDelete removes the load balancer instance and drops the finalizer once it is gone.
func (r *LimaClusterReconciler) reconcileDelete(ctx context.Context, limacluster *infrav1alpha1.LimaCluster) (ctrl.Result, error) {
	return r.Lima.reconcileDeleteInstance(ctx, LBInstanceName(limacluster), ClusterFinalizer, limacluster)
}

// SetupWithManager registers the controller with the manager.
func (r *LimaClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1alpha1.LimaCluster{}).
		Watches(&infrav1alpha1.LimaMachine{}, handler.EnqueueRequestsFromMapFunc(r.limaClustersForMachine)).
		Complete(reconcile.AsReconciler(r.Client, r))
}

// limaClustersForMachine maps a LimaMachine to its LimaCluster.
func (r *LimaClusterReconciler) limaClustersForMachine(ctx context.Context, obj client.Object) []reconcile.Request {
	limamachine, ok := obj.(*infrav1alpha1.LimaMachine)
	if !ok {
		return nil
	}

	machine, err := util.GetOwnerMachine(ctx, r.Client, limamachine.ObjectMeta)
	if err != nil || machine == nil {
		return nil
	}

	cluster, err := util.GetClusterFromMetadata(ctx, r.Client, machine.ObjectMeta)
	if err != nil || cluster == nil || !cluster.Spec.InfrastructureRef.IsDefined() {
		return nil
	}

	return []reconcile.Request{{
		Namespace: cluster.Namespace, Name: cluster.Spec.InfrastructureRef.Name,
	}}
}
