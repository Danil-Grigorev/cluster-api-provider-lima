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
	"slices"
	"time"

	"github.com/lima-vm/lima/v2/pkg/driverutil"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limayaml"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/cluster-api/controllers/clustercache"
	"sigs.k8s.io/cluster-api/util/patch"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
	"github.com/lima-vm/lima/v2/pkg/instance/hostname"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/cluster-api/util/finalizers"
)

// MachineFinalizer keeps the LimaMachine until its Lima instance is gone.
const MachineFinalizer = "limamachine.infrastructure.cluster.x-k8s.io"

// sharedNetworkName is the Lima managed network attached to machines that
// do not run with the vz driver; it needs the privileged helper set up on
// the host.
const sharedNetworkName = "shared"

// userV2NetworkName is the rootless Lima managed network the macOS and vz
// machines are attached to.
const userV2NetworkName = "user-v2"

// busyRetryDelay is how often to requeue while a Lima operation is in flight.
const busyRetryDelay = 5 * time.Second

// LimaMachineReconciler provisions and deletes Lima instances for LimaMachine objects.
type LimaMachineReconciler struct {
	// client.Client reads and writes Kubernetes objects for the reconciler.
	client.Client
	// Scheme resolves Go types to their GVKs for owner references and patches.
	Scheme *runtime.Scheme
	// LimaClient drives the Lima instances backing machines on the host.
	LimaClient limactl.Client
	// ClusterCache dials the workload cluster API server so the machine can stamp its Node.
	ClusterCache clustercache.ClusterCache
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limamachines,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limamachines/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limamachines/finalizers,verbs=update
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters;machines,verbs=get;list;watch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limamachinetemplates,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limavmtemplates,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch

// Reconcile provisions the Lima instance backing the machine and keeps
// its Ready condition in sync.
func (r *LimaMachineReconciler) Reconcile(ctx context.Context, limamachine *infrav1alpha1.LimaMachine) (_ ctrl.Result, reterr error) {
	log := log.FromContext(ctx)

	helper, err := patch.NewHelper(limamachine, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	defer func() {
		if patchErr := helper.Patch(ctx, limamachine); patchErr != nil {
			log.Error(patchErr, "Failed to patch LimaMachine")
			if reterr == nil {
				reterr = patchErr
			}
		}
	}()

	// Fetch the Machine.
	machine, err := util.GetOwnerMachine(ctx, r.Client, limamachine.ObjectMeta)
	if err != nil {
		return ctrl.Result{}, err
	}
	if machine == nil {
		// Note: If ownerRef was not set, there is nothing to delete. Remove
		// the finalizer so deletion can succeed; the deferred patch helper
		// persists the change.
		if !limamachine.DeletionTimestamp.IsZero() {
			controllerutil.RemoveFinalizer(limamachine, MachineFinalizer)
			return ctrl.Result{}, nil
		}
		log.Info("Waiting for Machine Controller to set OwnerRef on LimaMachine")
		return ctrl.Result{}, nil
	}

	// Fetch the Cluster.
	cluster, err := util.GetClusterFromMetadata(ctx, r.Client, machine.ObjectMeta)
	if err != nil {
		log.Info("LimaMachine owner Machine is missing cluster label or cluster does not exist")
		return ctrl.Result{}, err
	}
	if cluster == nil {
		log.Info(fmt.Sprintf("Please associate this machine with a cluster using the label %s: <name of cluster>", clusterv1.ClusterNameLabel))
		return ctrl.Result{}, nil
	}

	if !limamachine.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, limamachine)
	}

	if finalizerAdded, err := finalizers.EnsureFinalizer(ctx, r.Client, limamachine, MachineFinalizer); err != nil || finalizerAdded {
		return ctrl.Result{}, err
	}

	if !cluster.Spec.InfrastructureRef.IsDefined() {
		log.Info("Cluster infrastructureRef is not available yet")
		return ctrl.Result{}, nil
	}

	// Make sure bootstrap data is available and populated.
	if machine.Spec.Bootstrap.DataSecretName == nil {
		if !util.IsControlPlaneMachine(machine) && !conditions.IsTrue(cluster, clusterv1.ClusterControlPlaneInitializedCondition) {
			log.Info("Waiting for the control plane to be initialized")
			setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonWaitingForControlPlaneInitialized, "Waiting for the control plane to be initialized")
			return ctrl.Result{}, nil
		}
		log.Info("Waiting for the Bootstrap provider controller to set bootstrap data")
		setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonWaitingForBootstrapData, "Waiting for the Bootstrap provider controller to set bootstrap data")
		return ctrl.Result{}, nil
	}

	name := InstanceName(limamachine)
	st, err := r.LimaClient.GetStatus(ctx, name)
	if err != nil {
		return ctrl.Result{}, err
	}

	failed := st.OperationFailed()
	if failed {
		setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, st.OperationErrorMessage())
		log.Error(errors.New(st.OperationErrorMessage()), "Lima operation failed", "instance", name, "action", st.Operation.Action)
		return ctrl.Result{}, fmt.Errorf("get status failed: %s", st.OperationErrorMessage())
	}

	if st.OperationInProgress() {
		setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonCreating, fmt.Sprintf("Lima %q operation is in progress", st.Operation.Action))
		log.Info("Lima operation in progress, requeuing", "instance", name, "action", st.Operation.Action, "retryAfter", busyRetryDelay)
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}

	if st.Instance == nil {
		return r.createInstance(ctx, machine, limamachine)
	}

	if !limactl.IsRunning(st.Instance) {
		setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonNotRunning, fmt.Sprintf("Lima instance %q is not running (status: %s)", name, st.Instance.Status))
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}

	providerID := fmt.Sprintf("lima://%s", name)
	limamachine.Spec.ProviderID = providerID
	limamachine.Status.Addresses = machineAddresses(st)
	setReadyCondition(limamachine, metav1.ConditionTrue, infrav1alpha1.ReasonRunning, "Lima instance is running")

	if conditions.IsTrue(cluster, clusterv1.ClusterControlPlaneInitializedCondition) {
		remoteClient, err := r.ClusterCache.GetClient(ctx, client.ObjectKeyFromObject(cluster))
		if err != nil {
			log.Error(err, "Failed to get the workload cluster client")
			return ctrl.Result{}, err
		}
		if err := r.reconcileNode(ctx, remoteClient, limamachine); err != nil {
			return ctrl.Result{}, err
		}
	}

	return ctrl.Result{}, nil
}

// createInstance provisions the Lima instance backing the machine.
func (r *LimaMachineReconciler) createInstance(ctx context.Context, machine *clusterv1.Machine, limamachine *infrav1alpha1.LimaMachine) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	name := InstanceName(limamachine)

	setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonCreating, "creating Lima instance")

	log.Info("Creating Lima instance", "instance", name)
	bootstrapData, err := r.getBootstrapData(ctx, client.ObjectKey{
		Namespace: limamachine.Namespace,
		Name:      ptr.Deref(machine.Spec.Bootstrap.DataSecretName, ""),
	})
	if err != nil {
		setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
		return ctrl.Result{}, err
	}
	if err := limactl.ValidateBootstrapFormat(bootstrapData); err != nil {
		setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
		return ctrl.Result{}, err
	}
	vmTemplate, templateYAML, err := r.resolveTemplate(ctx, limamachine)
	if err != nil {
		setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
		return ctrl.Result{}, err
	}
	host, err := r.LimaClient.Host(ctx)
	if err != nil {
		setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
		return ctrl.Result{}, err
	}
	networks, err := machineNetwork(vmTemplate, host.GOOS)
	if err != nil {
		setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
		return ctrl.Result{}, err
	}
	if err := r.LimaClient.Start(ctx, name, limactl.StartRequest{
		Template:     limamachine.Spec.Image,
		TemplateYAML: string(templateYAML),
		CPUs:         limamachine.Spec.Resources.CPUs,
		Memory:       quantityToGiB(limamachine.Spec.Resources.Memory),
		Disk:         quantityToGiB(limamachine.Spec.Resources.Disk),
		Networks:     networks,
		Provision:    limactl.BuildSeedfromProvisions(bootstrapData),
	}); err != nil {
		if errors.Is(err, limactl.ErrBusy) {
			log.Info("Lima instance is busy, requeuing", "instance", name, "retryAfter", busyRetryDelay)
			return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
		}
		setReadyCondition(limamachine, metav1.ConditionFalse, infrav1alpha1.ReasonOperationFailed, err.Error())
		return ctrl.Result{}, err
	}

	return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
}

// machineAddresses builds the Machine contract addresses from the
// instance status: one InternalIP and internal DNS name
// once an address is known.
func machineAddresses(st *limactl.InstanceStatus) []clusterv1.MachineAddress {
	if st.Instance == nil {
		return nil
	}
	addresses := []clusterv1.MachineAddress{}
	for _, nw := range slices.Sorted(maps.Keys(st.NetworkIPs)) {
		addresses = append(addresses, clusterv1.MachineAddress{
			Type:    clusterv1.MachineInternalIP,
			Address: st.NetworkIPs[nw],
		})
	}
	if len(addresses) > 0 && st.Instance.Hostname != "" {
		addresses = append(addresses, clusterv1.MachineAddress{
			Type:    clusterv1.MachineInternalDNS,
			Address: st.Instance.Hostname + ".internal",
		})
	}
	return addresses
}

// reconcileNode stamps the workload cluster Node with the machine's providerID.
func (r *LimaMachineReconciler) reconcileNode(ctx context.Context, remoteClient client.Client, limamachine *infrav1alpha1.LimaMachine) error {
	log := log.FromContext(ctx)

	nodeName := hostname.FromInstName(InstanceName(limamachine))
	node := &corev1.Node{}
	if err := remoteClient.Get(ctx, client.ObjectKey{Name: nodeName}, node); err != nil {
		log.Error(err, "Failed to get the workload cluster Node", "node", nodeName)
		return err
	}

	// spec.providerID is immutable once set
	if node.Spec.ProviderID != "" {
		return nil
	}

	log.Info("Stamping providerID on workload cluster Node", "node", node.Name, "providerID", limamachine.Spec.ProviderID)
	base := node.DeepCopy()
	node.Spec.ProviderID = limamachine.Spec.ProviderID
	if err := remoteClient.Patch(ctx, node, client.MergeFrom(base)); err != nil {
		log.Error(err, "Failed to stamp providerID on the workload cluster Node", "node", nodeName)
		return err
	}

	return nil
}

// nodeName returns the name the kubelet registers the Node under.
func nodeName(limamachine *infrav1alpha1.LimaMachine) string {
	return hostname.FromInstName(InstanceName(limamachine))
}

// reconcileDelete removes the Lima instance and drops the finalizer once the instance is really gone.
func (r *LimaMachineReconciler) reconcileDelete(ctx context.Context, limamachine *infrav1alpha1.LimaMachine) (ctrl.Result, error) {
	log := log.FromContext(ctx)

	name := InstanceName(limamachine)
	log.Info("Deleting Lima instance", "instance", name)
	if err := r.LimaClient.Delete(ctx, name); err != nil {
		if errors.Is(err, limactl.ErrBusy) {
			log.Info("Lima instance is busy, requeuing delete", "instance", name, "retryAfter", busyRetryDelay)
			return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
		}
		return ctrl.Result{}, err
	}
	// Only drop the finalizer once the instance is really gone, otherwise a host-side delete failure orphans the VM.
	st, err := r.LimaClient.GetStatus(ctx, name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if st.Instance != nil {
		log.Info("Lima instance deletion in progress, requeuing", "instance", name, "retryAfter", busyRetryDelay)
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}
	controllerutil.RemoveFinalizer(limamachine, MachineFinalizer)
	return ctrl.Result{}, nil
}

// setReadyCondition sets the Ready condition and mirrors it into
// Status.Initialization.Provisioned, which the core Machine controller consumes.
func setReadyCondition(limamachine *infrav1alpha1.LimaMachine, status metav1.ConditionStatus, reason, message string) {
	conditions.Set(limamachine, metav1.Condition{
		Type:    infrav1alpha1.ReadyCondition,
		Status:  status,
		Reason:  reason,
		Message: message,
	})
	if status == metav1.ConditionTrue {
		limamachine.Status.Initialization.Provisioned = new(true)
	}
}

// templateRefIndexField indexes LimaMachines under the effective
// namespace/name of their spec.templateRef.
const templateRefIndexField = ".spec.templateRef"

// SetupWithManager watches LimaMachines and their owner Machines.
func (r *LimaMachineReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &infrav1alpha1.LimaMachine{}, templateRefIndexField, indexLimaMachineByTemplateRef); err != nil {
		return err
	}
	clusterToLimaMachines, err := util.ClusterToTypedObjectsMapper(mgr.GetClient(), &infrav1alpha1.LimaMachineList{}, mgr.GetScheme())
	if err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1alpha1.LimaMachine{}).
		Watches(&clusterv1.Machine{}, handler.EnqueueRequestsFromMapFunc(util.MachineToInfrastructureMapFunc(infrav1alpha1.GroupVersion.WithKind(infrav1alpha1.LimaMachineKind)))).
		Watches(&infrav1alpha1.LimaVMTemplate{}, handler.EnqueueRequestsFromMapFunc(r.limaMachinesReferencingTemplate)).
		Watches(&infrav1alpha1.LimaCluster{}, handler.EnqueueRequestsFromMapFunc(r.limaMachinesForCluster)).
		Watches(&clusterv1.Cluster{}, handler.EnqueueRequestsFromMapFunc(clusterToLimaMachines)).
		Complete(reconcile.AsReconciler(r.Client, r))
}

// indexLimaMachineByTemplateRef indexes a LimaMachine by template reference usage.
func indexLimaMachineByTemplateRef(obj client.Object) []string {
	limamachine, ok := obj.(*infrav1alpha1.LimaMachine)
	if !ok || limamachine == nil || limamachine.Spec.TemplateRef == nil {
		return nil
	}

	ref := limamachine.Spec.TemplateRef
	return []string{client.ObjectKey{
		Namespace: cmp.Or(ref.Namespace, limamachine.Namespace),
		Name:      ref.Name,
	}.String()}
}

// limaMachinesReferencingTemplate maps a LimaVMTemplate to the
// spec.templateRef with reference to it.
func (r *LimaMachineReconciler) limaMachinesReferencingTemplate(ctx context.Context, obj client.Object) []reconcile.Request {
	var machines infrav1alpha1.LimaMachineList
	objKey := client.ObjectKeyFromObject(obj).String()
	if err := r.List(ctx, &machines, client.MatchingFields{templateRefIndexField: objKey}); err != nil {
		log.FromContext(ctx).Error(err, "Failed to list LimaMachines for LimaVMTemplate watch")
		return nil
	}

	requests := []reconcile.Request{}
	for _, machine := range machines.Items {
		requests = append(requests, reconcile.Request{
			NamespacedName: client.ObjectKeyFromObject(&machine),
		})
	}
	return requests
}

// limaMachinesForCluster maps a LimaCluster to the LimaMachines.
func (r *LimaMachineReconciler) limaMachinesForCluster(ctx context.Context, obj client.Object) (requests []reconcile.Request) {
	limacluster, ok := obj.(*infrav1alpha1.LimaCluster)
	if !ok {
		return nil
	}

	machines := &infrav1alpha1.LimaMachineList{}
	if err := r.List(ctx, machines,
		client.InNamespace(limacluster.Namespace),
		client.MatchingLabels{clusterv1.ClusterNameLabel: limacluster.Name},
	); err != nil {
		log.FromContext(ctx).Error(err, "Failed to list LimaMachines for LimaCluster watch")
		return nil
	}

	for _, machine := range machines.Items {
		requests = append(requests, reconcile.Request{
			NamespacedName: client.ObjectKeyFromObject(&machine),
		})
	}

	return requests
}

// InstanceName derives the Lima instance name from the object's namespace and name.
func InstanceName(limamachine *infrav1alpha1.LimaMachine) string {
	return limactl.SanitizeInstanceName(limamachine.Namespace, limamachine.Name)
}

var oneGiB = resource.MustParse("1Gi")

// quantityToGiB converts a quantity to GiB; nil means "use the Lima template default".
func quantityToGiB(q *resource.Quantity) float32 {
	if q == nil {
		return 0
	}
	return float32(q.Value() / oneGiB.Value())
}

// getBootstrapData reads the bootstrap data secret and returns its value.
func (r *LimaMachineReconciler) getBootstrapData(ctx context.Context, key client.ObjectKey) (string, error) {
	s := &corev1.Secret{}
	if err := r.Get(ctx, key, s); err != nil {
		return "", fmt.Errorf("failed to retrieve bootstrap data secret %s: %w", key.Name, err)
	}

	value, ok := s.Data["value"]
	if !ok {
		return "", fmt.Errorf("error retrieving bootstrap data: secret %s value key is missing", key.Name)
	}

	return string(value), nil
}

// resolveTemplate resolves the declarative Lima template referenced by
// spec.templateRef.
func (r *LimaMachineReconciler) resolveTemplate(ctx context.Context, limamachine *infrav1alpha1.LimaMachine) (*infrav1alpha1.LimaVMTemplate, []byte, error) {
	ref := limamachine.Spec.TemplateRef
	if ref == nil {
		return nil, nil, nil
	}
	namespace := cmp.Or(ref.Namespace, limamachine.Namespace)
	vmTemplate := &infrav1alpha1.LimaVMTemplate{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: ref.Name}, vmTemplate); err != nil {
		return nil, nil, fmt.Errorf("LimaVMTemplate %s/%s not found: %w", namespace, ref.Name, err)
	}
	templateYAML, err := marshalLimaTemplate(&vmTemplate.Spec.Template)
	if err != nil {
		return nil, nil, err
	}
	return vmTemplate, templateYAML, nil
}

// machineNetwork returns the Lima networks to attach the machine to.
func machineNetwork(vmTemplate *infrav1alpha1.LimaVMTemplate, hostGOOS string) ([]limatype.Network, error) {
	y := &limatype.LimaYAML{}
	if vmTemplate != nil && vmTemplate.Spec.Template.VMType != nil {
		y.VMType = vmTemplate.Spec.Template.VMType
	}
	if err := driverutil.ResolveVMType(y); err != nil {
		return nil, err
	}
	return networksFor(hostGOOS, *y.VMType), nil
}

// networksFor returns the VM-to-VM Lima network for an instance on the
// given OS running the given driver.
func networksFor(goos string, vmType limatype.VMType) []limatype.Network {
	if goos == "darwin" || vmType == limatype.VZ {
		return []limatype.Network{{Lima: userV2NetworkName}}
	}
	// user-v2 is not used on Linux: its user-mode daemon breaks under the
	// sustained internal traffic of cluster bootstrap. The shared managed
	// network carries vm-to-vm and host-to-vm traffic on a kernel bridge.
	return []limatype.Network{{Lima: sharedNetworkName}}
}

// marshalLimaTemplate converts a declarative Lima template to Lima
// template bytes via Lima's own marshaller.
func marshalLimaTemplate(t *infrav1alpha1.LimaTemplate) ([]byte, error) {
	y := &limatype.LimaYAML{}
	for _, b := range t.Base {
		y.Base = append(y.Base, limatype.LocatorWithDigest{URL: b})
	}
	if t.VMType != nil {
		y.VMType = new(*t.VMType)
	}
	if t.Arch != nil {
		y.Arch = new(*t.Arch)
	}
	if t.CPUs != nil {
		y.CPUs = new(int(*t.CPUs))
	}
	if t.Memory != nil {
		y.Memory = new(t.Memory.String())
	}
	if t.Disk != nil {
		y.Disk = new(t.Disk.String())
	}
	for _, m := range t.Mounts {
		y.Mounts = append(y.Mounts, limatype.Mount{
			Location:   m.Location,
			MountPoint: m.MountPoint,
			Writable:   m.Writable,
		})
	}
	for _, p := range t.Provision {
		y.Provision = append(y.Provision, limatype.Provision{
			Mode:   p.Mode,
			Script: p.Script,
			ProvisionData: limatype.ProvisionData{
				Content:     p.Content,
				Owner:       p.Owner,
				Path:        p.Path,
				Permissions: p.Permissions,
			},
		})
	}
	y.Env = map[string]string{}
	for k, v := range t.Env {
		y.Env[k] = v
	}
	if t.Containerd != nil {
		y.Containerd = limatype.Containerd{System: t.Containerd.System, User: t.Containerd.User}
	}
	for _, probe := range t.Probes {
		y.Probes = append(y.Probes, limatype.Probe{
			Mode:        probe.Mode,
			Description: probe.Description,
			Script:      probe.Script,
			Hint:        probe.Hint,
		})
	}
	return limayaml.Marshal(y, false)
}
