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
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/lima-vm/lima/v2/pkg/driverutil"
	"github.com/lima-vm/lima/v2/pkg/instance/hostname"
	"github.com/lima-vm/lima/v2/pkg/limatype"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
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
	Scheme     *runtime.Scheme
	LimaClient limactl.Client
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limaclusters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limaclusters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limaclusters/finalizers,verbs=update
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limamachines,verbs=get;list;watch
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters;machines,verbs=get;list;watch

// Reconcile provisions the cluster's load balancer and publishes the control plane endpoint.
func (r *LimaClusterReconciler) Reconcile(ctx context.Context, limacluster *infrav1alpha1.LimaCluster) (_ ctrl.Result, reterr error) {
	log := log.FromContext(ctx)

	helper, err := patch.NewHelper(limacluster, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	defer func() {
		if patchErr := helper.Patch(ctx, limacluster); patchErr != nil {
			log.Error(patchErr, "Failed to patch LimaCluster")
			if reterr == nil {
				reterr = patchErr
			}
		}
	}()

	// Fetch the Cluster.
	cluster, err := util.GetOwnerCluster(ctx, r.Client, limacluster.ObjectMeta)
	if err != nil {
		return ctrl.Result{}, err
	}
	if cluster == nil {
		// Note: If ownerRef was not set, there is nothing to delete. Remove
		if !limacluster.DeletionTimestamp.IsZero() {
			controllerutil.RemoveFinalizer(limacluster, ClusterFinalizer)
			return ctrl.Result{}, nil
		}
		log.Info("Waiting for Cluster Controller to set OwnerRef on LimaCluster")
		return ctrl.Result{}, nil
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

	// 1. Collect the load balancer backends from the cluster's machines.
	backends, err := r.clusterBackends(ctx, limacluster, cluster)
	if err != nil {
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
		return ctrl.Result{}, err
	}

	// 2. Write the load balancer config to the instance's host-side mount directory.
	lbName := LBInstanceName(limacluster)
	config, err := renderHaproxyConfig(backends)
	if err != nil {
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
		return ctrl.Result{}, err
	}
	if err := r.LimaClient.WriteLBConfig(ctx, lbName, config); err != nil {
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
		return ctrl.Result{}, err
	}

	// 3. Ensure the load balancer instance is running.
	host, err := r.LimaClient.Host(ctx)
	if err != nil {
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
		return ctrl.Result{}, err
	}
	networks, err := lbNetworks(host.GOOS)
	if err != nil {
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
		return ctrl.Result{}, err
	}
	st, err := r.LimaClient.GetStatus(ctx, lbName)
	if err != nil {
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
		return ctrl.Result{}, err
	}
	if st.OperationFailed() {
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, st.OperationErrorMessage())
		log.Error(errors.New(st.OperationErrorMessage()), "Lima operation failed", "instance", lbName, "action", st.Operation.Action)
		return ctrl.Result{}, fmt.Errorf("get status failed: %s", st.OperationErrorMessage())
	}
	if st.OperationInProgress() {
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonCreating, fmt.Sprintf("Lima %q operation is in progress", st.Operation.Action))
		log.Info("Lima operation in progress, requeuing", "instance", lbName, "action", st.Operation.Action, "retryAfter", busyRetryDelay)
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}
	if st.Instance == nil {
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonCreating, "creating the load balancer instance")
		log.Info("Creating the load balancer instance", "instance", lbName)
		templateYAML, err := lbTemplateYAML(lbName)
		if err != nil {
			setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
			return ctrl.Result{}, err
		}
		if err := r.LimaClient.Start(ctx, lbName, limactl.StartRequest{
			TemplateYAML: string(templateYAML),
			Flavor:       limactl.FlavorLB,
			Disk:         lbDiskGiB,
			Networks:     networks,
		}); err != nil {
			if errors.Is(err, limactl.ErrBusy) {
				log.Info("Lima instance is busy, requeuing", "instance", lbName, "retryAfter", busyRetryDelay)
				return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
			}
			setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}
	if !limactl.IsRunning(st.Instance) {
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonNotRunning, fmt.Sprintf("Lima instance %q is not running (status: %s)", lbName, st.Instance.Status))
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}
	frontendIP := lbFrontendIP(st)
	if frontendIP == "" {
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonCreating, fmt.Sprintf("the load balancer instance %q holds no address on the host-access network yet", lbName))
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}

	// 4. Publish the endpoint on the LimaCluster.
	publishControlPlaneEndpoint(limacluster, lbEndpointHost(lbName, networks, frontendIP))

	// 5. The cluster is ready once the load balancer serves the endpoint.
	setClusterReadyCondition(limacluster, metav1.ConditionTrue, infrav1alpha1.ReasonRunning, "The load balancer instance is running")
	return ctrl.Result{}, nil
}

// LBInstanceName derives the load balancer instance name from the LimaCluster.
func LBInstanceName(limacluster *infrav1alpha1.LimaCluster) string {
	return limactl.SanitizeInstanceName(limacluster.Namespace, limacluster.Name+"-lb")
}

// clusterBackends collects the load balancer backends from the cluster's machines.
func (r *LimaClusterReconciler) clusterBackends(ctx context.Context, limacluster *infrav1alpha1.LimaCluster, cluster *clusterv1.Cluster) ([]lbBackend, error) {
	machines := &infrav1alpha1.LimaMachineList{}
	if err := r.List(ctx, machines,
		client.InNamespace(limacluster.Namespace),
		client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name},
	); err != nil {
		return nil, fmt.Errorf("failed to list the cluster machines: %w", err)
	}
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
	return backends, nil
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
func lbTemplateYAML(instanceName string) ([]byte, error) {
	t := &infrav1alpha1.LimaTemplate{
		Base: []string{"template:_images/ubuntu-lts"},
		Mounts: []infrav1alpha1.LimaMount{{
			Location:   filepath.Join(limactl.LBConfigDir, instanceName),
			MountPoint: ptr.To(limactl.LBMountPoint()),
			Writable:   ptr.To(true),
		}},
	}
	return marshalLimaTemplate(t)
}

// lbNetworks returns the Lima networks of the load balancer instance.
func lbNetworks(hostGOOS string) ([]limatype.Network, error) {
	y := &limatype.LimaYAML{}
	if err := driverutil.ResolveVMType(y); err != nil {
		return nil, err
	}
	networks := networksFor(hostGOOS, *y.VMType)
	if hostGOOS == "darwin" || *y.VMType == limatype.VZ {
		networks = append(networks, limatype.Network{VZNAT: ptr.To(true)})
	}
	return networks, nil
}

// lbFrontendIP returns the load balancer's host-access address, empty if not yet assigned.
func lbFrontendIP(st *limactl.InstanceStatus) string {
	for _, name := range []string{limactl.VZNATNetworkName, sharedNetworkName} {
		if ip, ok := st.NetworkIPs[name]; ok && ip != "" {
			return ip
		}
	}
	return ""
}

// lbHostname returns the load balancer's guest DNS name.
func lbHostname(lbName string) string {
	return hostname.FromInstName(lbName) + ".internal"
}

// lbEndpointHost returns the control-plane endpoint host: the frontend IP on
// the shared network, where guest DNS does not resolve, and the guest DNS
// name otherwise.
func lbEndpointHost(lbName string, networks []limatype.Network, frontendIP string) string {
	for _, network := range networks {
		if network.Lima == sharedNetworkName {
			return frontendIP
		}
	}
	return lbHostname(lbName)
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
	log := log.FromContext(ctx)

	name := LBInstanceName(limacluster)
	log.Info("Deleting the load balancer instance", "instance", name)
	if err := r.LimaClient.Delete(ctx, name); err != nil {
		if errors.Is(err, limactl.ErrBusy) {
			log.Info("Lima instance is busy, requeuing delete", "instance", name, "retryAfter", busyRetryDelay)
			return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
		}
		return ctrl.Result{}, err
	}
	st, err := r.LimaClient.GetStatus(ctx, name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if st.Instance != nil {
		log.Info("Lima instance deletion in progress, requeuing", "instance", name, "retryAfter", busyRetryDelay)
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}
	controllerutil.RemoveFinalizer(limacluster, ClusterFinalizer)
	return ctrl.Result{}, nil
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
