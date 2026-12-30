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

	"github.com/coredns/corefile-migration/migration/corefile"
	"github.com/lima-vm/lima/v2/pkg/instance/hostname"
	"github.com/lima-vm/lima/v2/pkg/limatype"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	corev1apply "k8s.io/client-go/applyconfigurations/core/v1"
	discoveryv1apply "k8s.io/client-go/applyconfigurations/discovery/v1"
	metav1apply "k8s.io/client-go/applyconfigurations/meta/v1"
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

// lbPort is the control plane port the load balancer serves.
const lbPort = 6443

// lbDiskGiB is the disk size of the load balancer instance in GiB.
const lbDiskGiB = 5

// lbDNSNamespace is the namespace that holds the load balancer DNS objects.
const lbDNSNamespace = "cali-system"

// lbFieldOwner is the server-side apply field manager for the load balancer DNS objects.
const lbFieldOwner = "cluster-api-provider-lima"

// lbRewritePattern is the stable hostname pattern of the load balancer DNS rewrite rule.
const lbRewritePattern = `^lima-(.*)\.local\.?$`

// lbRewriteArgs is the CoreDNS rewrite rule that maps load balancer hostnames to their services.
var lbRewriteArgs = []string{"name", "regex", lbRewritePattern, "lima-{1}." + lbDNSNamespace + ".svc.cluster.local."}

// LimaClusterReconciler reconciles a LimaCluster object.
type LimaClusterReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	Lima   *LimaClient
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limaclusters,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limaclusters/status,verbs=patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limamachines,verbs=get;list;watch
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=discovery.k8s.io,resources=endpointslices,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;patch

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

	config, err := r.lbConfig(machines)
	if err != nil {
		return ctrl.Result{}, err
	}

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

	if st.Instance == nil {
		return r.createInstance(ctx, limacluster, st.HostVMType)
	}

	if !limactl.IsRunning(st.Instance) {
		setClusterReadyCondition(limacluster, metav1.ConditionFalse, infrav1alpha1.ReasonNotRunning, fmt.Sprintf("Lima instance %q is not running (status: %s)", lbName, st.Instance.Status))
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}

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
		if err := r.ensureLBDNS(ctx, limacluster, lbName, addr); err != nil {
			return ctrl.Result{}, err
		}
	}

	if limacluster.Spec.ControlPlaneEndpoint.Host != "" && limacluster.Spec.ControlPlaneEndpoint.Port != 0 {
		setClusterReadyCondition(limacluster, metav1.ConditionTrue, infrav1alpha1.ReasonRunning, "The load balancer instance is running")
		return ctrl.Result{}, nil
	}

	publishControlPlaneEndpoint(limacluster, lbHostname(lbName))
	log.Info("Published the control plane endpoint", "host", limacluster.Spec.ControlPlaneEndpoint.Host, "port", limacluster.Spec.ControlPlaneEndpoint.Port)

	setClusterReadyCondition(limacluster, metav1.ConditionTrue, infrav1alpha1.ReasonRunning, "The load balancer instance is running")

	return ctrl.Result{}, nil
}

// createInstance creates the load balancer instance.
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

// lbConfig renders the load balancer config from the cluster machines.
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

type lbBackend struct {
	Name    string
	Address string
}

// renderHaproxyConfig renders the HAProxy config from the backends.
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

// lbTemplateYAML builds the load balancer Lima template.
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

// lbNetworks returns the networks to attach the load balancer to.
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

// lbAddress picks the address to publish for the load balancer.
func lbAddress(ips map[string]string) (string, bool) {
	if ip, ok := ips[limactl.VZNATNetworkName]; ok {
		return ip, true
	}

	for _, name := range slices.Sorted(maps.Keys(ips)) {
		return ips[name], true
	}

	return "", false
}

// lbHostname returns the mDNS hostname of the load balancer instance.
func lbHostname(lbName string) string {
	return hostname.FromInstName(lbName) + ".local"
}

// ensureLBDNS ensures the DNS objects that resolve the load balancer hostname.
func (r *LimaClusterReconciler) ensureLBDNS(ctx context.Context, limacluster *infrav1alpha1.LimaCluster, lbName, addr string) error {
	if err := r.ensureCoreDNSRewrite(ctx); err != nil {
		return err
	}

	svcName := hostname.FromInstName(lbName)

	ownerRef := metav1apply.OwnerReference().
		WithAPIVersion(infrav1alpha1.GroupVersion.String()).
		WithKind(infrav1alpha1.LimaClusterKind).
		WithName(limacluster.Name).
		WithUID(limacluster.UID).
		WithController(true)

	svc := corev1apply.Service(svcName, lbDNSNamespace).
		WithOwnerReferences(ownerRef).
		WithLabels(map[string]string{
			clusterv1.ClusterNameLabel: limacluster.Name,
		}).
		WithSpec(corev1apply.ServiceSpec().
			WithClusterIP(string(corev1.ClusterIPNone)).
			WithPorts(corev1apply.ServicePort().
				WithPort(lbPort).
				WithProtocol(corev1.ProtocolTCP)))

	if err := r.Apply(ctx, svc, client.FieldOwner(lbFieldOwner), client.ForceOwnership); err != nil {
		return fmt.Errorf("failed to apply the load balancer service: %w", err)
	}

	slice := discoveryv1apply.EndpointSlice(svcName, lbDNSNamespace).
		WithOwnerReferences(ownerRef).
		WithLabels(map[string]string{
			clusterv1.ClusterNameLabel:   limacluster.Name,
			discoveryv1.LabelServiceName: svcName,
		}).
		WithAddressType(discoveryv1.AddressTypeIPv4).
		WithPorts(discoveryv1apply.EndpointPort().
			WithPort(lbPort).
			WithProtocol(corev1.ProtocolTCP)).
		WithEndpoints(discoveryv1apply.Endpoint().
			WithAddresses(addr))

	if err := r.Apply(ctx, slice, client.FieldOwner(lbFieldOwner), client.ForceOwnership); err != nil {
		return fmt.Errorf("failed to apply the load balancer endpoint slice: %w", err)
	}

	return nil
}

// ensureCoreDNSRewrite ensures the CoreDNS rewrite rule is present in the Corefile.
func (r *LimaClusterReconciler) ensureCoreDNSRewrite(ctx context.Context) error {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "coredns", Namespace: "kube-system"},
	}

	if err := r.Get(ctx, client.ObjectKeyFromObject(cm), cm); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}

		return fmt.Errorf("failed to get the CoreDNS ConfigMap: %w", err)
	}

	helper, err := patch.NewHelper(cm, r.Client)
	if err != nil {
		return fmt.Errorf("failed to create the patch helper: %w", err)
	}

	corefileText, ok := cm.Data["Corefile"]
	if !ok {
		return nil
	}

	cf, err := corefile.New(corefileText)
	if err != nil {
		return fmt.Errorf("failed to parse the Corefile: %w", err)
	}

	serverIdx := slices.IndexFunc(cf.Servers, func(s *corefile.Server) bool {
		return slices.Contains(s.DomPorts, ".:53")
	})
	if serverIdx < 0 {
		return errors.New("the CoreDNS ConfigMap has no .:53 server block")
	}

	server := cf.Servers[serverIdx]

	server.Plugins = slices.DeleteFunc(server.Plugins, func(p *corefile.Plugin) bool {
		return p.Name == "rewrite" && len(p.Args) >= 3 && p.Args[2] == lbRewritePattern
	})
	server.Plugins = append(server.Plugins, &corefile.Plugin{Name: "rewrite", Args: lbRewriteArgs})

	out := cf.ToString()
	if out == corefileText {
		return nil
	}

	cm.Data["Corefile"] = out

	if err := helper.Patch(ctx, cm); err != nil {
		return fmt.Errorf("failed to update the CoreDNS ConfigMap: %w", err)
	}

	return nil
}

// deleteLBDNS removes the DNS objects of the load balancer.
func (r *LimaClusterReconciler) deleteLBDNS(ctx context.Context, lbName string) error {
	svcName := hostname.FromInstName(lbName)

	objects := []client.Object{
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: svcName, Namespace: lbDNSNamespace}},
		&discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Name: svcName, Namespace: lbDNSNamespace}},
	}

	for _, obj := range objects {
		if err := r.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}

	return nil
}

// publishControlPlaneEndpoint publishes the control plane endpoint on the LimaCluster.
func publishControlPlaneEndpoint(limacluster *infrav1alpha1.LimaCluster, host string) {
	limacluster.Spec.ControlPlaneEndpoint.Host = cmp.Or(limacluster.Spec.ControlPlaneEndpoint.Host, host)
	limacluster.Spec.ControlPlaneEndpoint.Port = cmp.Or(limacluster.Spec.ControlPlaneEndpoint.Port, lbPort)
}

// setClusterReadyCondition sets the Ready condition on the LimaCluster.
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

// reconcileDelete removes the load balancer instance.
func (r *LimaClusterReconciler) reconcileDelete(ctx context.Context, limacluster *infrav1alpha1.LimaCluster) (ctrl.Result, error) {
	if err := r.deleteLBDNS(ctx, LBInstanceName(limacluster)); err != nil {
		return ctrl.Result{}, err
	}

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
