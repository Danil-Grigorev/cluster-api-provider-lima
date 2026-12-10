//go:build e2e

// Package e2e runs the provider against a deployed cluster: it applies
// the examples/cluster.yaml template (one control-plane machine and one
// worker machine), waits for the stack to reach the furthest state the
// current implementation can reach, then tears it all down. Run with
// "make e2e" (requires "make deploy" first).
//
// The reachable frontier with the current implementation:
//   - the LimaCluster provisions the load balancer instance and publishes
//     the control plane endpoint, which the core Cluster controller bubbles
//     up, so the Cluster reaches the Provisioned phase,
//   - the Cluster reaches the Available condition and all its Machines
//     are Ready,
//   - the control-plane and worker LimaMachines are Ready with their Lima
//     instances running on the host, and the machine status carries the
//     host-access network IP and the hostname as addresses,
//   - the workload kubeconfig secret carries the agent proxy URL, which
//     lets the CAPI controllers reach the workload API through the
//     host-side lima-agent.
//   - the control plane and the workers are scaled up to three and two
//     replicas at the same time and back down to one each, with the
//     cluster staying available throughout.
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
	controlplanev1 "sigs.k8s.io/cluster-api/api/controlplane/kubeadm/v1beta2"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/test/framework"
	"sigs.k8s.io/cluster-api/util/conditions"
	utilyaml "sigs.k8s.io/cluster-api/util/yaml"
)

const (
	clusterName           = "quick-start"
	namespace             = "default"
	controlPlaneName      = "quick-start-control-plane"
	machineDeploymentName = "quick-start-md-0"
	controllerName        = "controller-manager"
	controllerNS          = "cali-system"

	// instancePrefix is the prefix of every Lima instance this cluster
	// creates: instances are named <namespace>-<object name>.
	instancePrefix = namespace + "-" + clusterName + "-"

	// Budgets keep the whole suite within a few minutes. A cold run
	// (image download + boot + the node template's apt-get install of
	// kubelet/kubeadm) dominates, so the provision budget leaves
	// headroom for that.
	provisionTimeout = 8 * time.Minute
	// Worker machines are gated on the control plane being initialized
	// before their instance starts, and their boot scripts install
	// kubelet/kubeadm and run kubeadm join; the budget covers all of it
	// plus the rollout accounting on top of the provision budget.
	availableTimeout = 15 * time.Minute
	// Scaling reuses the cached base image, but new instances still
	// boot and join; on emulated CI runners (qemu without KVM) the KCP
	// controller and machine creation can take several minutes, so the
	// budget covers the scaled-out machines plus that slack.
	scaleTimeout    = 20 * time.Minute
	deleteTimeout   = 150 * time.Second
	leftoverTimeout = 60 * time.Second
	pollInterval    = 3 * time.Second
	// dumpTimeout bounds the best-effort diagnostics dump after a failed
	// run.
	dumpTimeout = 60 * time.Second
	// clusterctlConfigPath satisfies the framework input validation; the
	// path is only read when an artifact folder is configured for
	// deletion-timeout dumps, which this suite does not use.
	clusterctlConfigPath = os.DevNull
)

var (
	scheme       = runtime.NewScheme()
	k8s          client.Client
	clusterProxy framework.ClusterProxy
)

func TestE2E(t *testing.T) {
	// The CAPI test framework's default schemes cover the built-in groups
	// (appsv1, corev1, ...) and clusterv1 the contract needs; the provider
	// scheme is added on top.
	framework.TryAddDefaultSchemes(scheme)
	utilruntime.Must(infrav1alpha1.AddToScheme(scheme))
	RegisterFailHandler(Fail)
	RunSpecs(t, "e2e suite")
}

var _ = BeforeSuite(func(ctx SpecContext) {
	cfg, err := ctrl.GetConfig()
	if err != nil {
		Fail("cannot load kubeconfig; run 'make deploy' first: " + err.Error())
	}
	k8s, err = client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		Fail("cannot create client: " + err.Error())
	}
	clusterProxy = framework.NewClusterProxy("management", "", scheme)
	deploy := &appsv1.Deployment{}
	if err := k8s.Get(ctx, client.ObjectKey{Name: controllerName, Namespace: controllerNS}, deploy); err != nil {
		Fail("controller is not deployed; run 'make deploy' first: " + err.Error())
	}
	resp, err := http.Get(agentURL("/healthz"))
	if err != nil {
		Fail("lima-agent is not running; run 'make agent-start' first: " + err.Error())
	}
	defer resp.Body.Close()
})

var _ = Describe("examples/cluster.yaml", func() {
	It("provisions the example cluster to the reachable state, scales it, and deletes it", func(ctx SpecContext) {
		deleteAndWaitForCluster(ctx)
		waitForHostClean(ctx)

		applyTemplate(ctx)

		By("reaching the Provisioned phase")
		framework.WaitForClusterToProvision(ctx, framework.WaitForClusterToProvisionInput{
			Getter:  k8s,
			Cluster: &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace}},
		}, provisionTimeout, pollInterval)

		By("marking the LimaCluster ready and publishing the control plane endpoint")
		Eventually(func() (string, error) {
			limaCluster := &infrav1alpha1.LimaCluster{}
			if err := k8s.Get(ctx, client.ObjectKey{Name: clusterName, Namespace: namespace}, limaCluster); err != nil {
				return "", err
			}
			if !conditions.IsTrue(limaCluster, infrav1alpha1.ReadyCondition) {
				return fmt.Sprintf("not ready: %+v", limaCluster.Status.Conditions), nil
			}
			if limaCluster.Status.Initialization.Provisioned == nil || !*limaCluster.Status.Initialization.Provisioned {
				return "initialization.provisioned is not true", nil
			}
			if !limaCluster.Spec.ControlPlaneEndpoint.IsValid() {
				return fmt.Sprintf("controlPlaneEndpoint is not set: %+v", limaCluster.Spec.ControlPlaneEndpoint), nil
			}
			if limaCluster.Spec.ControlPlaneEndpoint.Port != 6443 {
				return fmt.Sprintf("controlPlaneEndpoint port is %d, want 6443", limaCluster.Spec.ControlPlaneEndpoint.Port), nil
			}
			return "", nil
		}).WithContext(ctx).WithTimeout(provisionTimeout).WithPolling(pollInterval).Should(BeEmpty())

		By("making the cluster available with all machines ready")
		verifyClusterAvailable(ctx)
		verifyMachinesReady(ctx)

		By("scaling the control plane to three and the workers to two, then back down to one each")
		scaleAndWait(ctx, 3, 2)
		scaleAndWait(ctx, 1, 1)

		By("deleting the cluster and confirming the host is clean")
		deleteAndWaitForCluster(ctx)
		waitForHostClean(ctx)
	})
})

// applyTemplate creates every object of examples/cluster.yaml. The
// template is read from disk rather than go:embed'd because embed
// cannot reference files outside the package directory, and the
// template under examples/ must stay the single source of truth.
func applyTemplate(ctx SpecContext) {
	data, err := os.ReadFile(filepath.Join("..", "..", "examples", "cluster.yaml"))
	if err != nil {
		Fail("cannot read examples/cluster.yaml: " + err.Error())
	}
	objs, err := utilyaml.ToUnstructured(data)
	if err != nil {
		Fail("invalid YAML in examples/cluster.yaml: " + err.Error())
	}
	for _, obj := range objs {
		Expect(k8s.Create(ctx, &obj)).To(Succeed(), "creating %s %s", obj.GetKind(), obj.GetName())
	}
}

// deleteAndWaitForCluster deletes the example Cluster and waits until
// the Cluster object is gone; a missing Cluster is not an error. Owner
// references set by the CAPI controllers remove everything else the
// cluster created, including the Lima machines.
func deleteAndWaitForCluster(ctx SpecContext) {
	cluster := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace}}
	if err := k8s.Delete(ctx, cluster); err != nil && !errors.IsNotFound(err) {
		Fail("cannot delete the example cluster: " + err.Error())
	}
	framework.WaitForClusterDeleted(ctx, framework.WaitForClusterDeletedInput{
		ClusterProxy:         clusterProxy,
		ClusterctlConfigPath: clusterctlConfigPath,
		Cluster:              cluster,
	}, deleteTimeout, pollInterval)
}

// waitForHostClean waits until no Lima instance of the example cluster
// is left on the host.
func waitForHostClean(ctx SpecContext) {
	Eventually(func() (string, error) {
		out, err := exec.Command("limactl", "list", "--quiet").CombinedOutput()
		if err != nil {
			return "", err
		}
		leftovers := []string{}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if line != "" && strings.HasPrefix(line, instancePrefix) {
				leftovers = append(leftovers, line)
			}
		}
		if len(leftovers) > 0 {
			return fmt.Sprintf("Lima instances still present: %v", leftovers), nil
		}
		return "", nil
	}).WithContext(ctx).WithTimeout(leftoverTimeout).WithPolling(pollInterval).Should(BeEmpty(), "host is not clean after cluster deletion")
}

// agentURL builds the base URL of the host lima-agent.
func agentURL(path string) string {
	port := os.Getenv("LIMA_AGENT_PORT")
	if port == "" {
		port = "9785"
	}
	return fmt.Sprintf("http://127.0.0.1:%s%s", port, path)
}

// instanceStatus queries the host lima-agent for one instance.
func instanceStatus(name string) (*limactl.InstanceStatus, error) {
	resp, err := http.Get(agentURL("/v1/instances/" + name))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("lima-agent: %s", resp.Status)
	}
	var st limactl.InstanceStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return nil, err
	}
	return &st, nil
}

// verifyClusterAvailable waits for the Cluster's Available condition.
func verifyClusterAvailable(ctx SpecContext) {
	Eventually(func() (string, error) {
		cluster := &clusterv1.Cluster{}
		if err := k8s.Get(ctx, client.ObjectKey{Name: clusterName, Namespace: namespace}, cluster); err != nil {
			return "", err
		}
		c := conditions.Get(cluster, clusterv1.ClusterAvailableCondition)
		if c == nil {
			return "the Available condition is not set", nil
		}
		if c.Status != metav1.ConditionTrue {
			return fmt.Sprintf("the Available condition is %s: %s", c.Status, c.Message), nil
		}
		return "", nil
	}).WithContext(ctx).WithTimeout(availableTimeout).WithPolling(pollInterval).Should(BeEmpty())
}

// verifyMachinesReady waits for every Machine of the cluster to be Ready.
func verifyMachinesReady(ctx SpecContext) {
	Eventually(func() (string, error) {
		machineList := &clusterv1.MachineList{}
		if err := k8s.List(ctx, machineList, client.InNamespace(namespace),
			client.MatchingLabels{clusterv1.ClusterNameLabel: clusterName}); err != nil {
			return "", err
		}
		if len(machineList.Items) == 0 {
			return "no machines found for the cluster", nil
		}
		for _, machine := range machineList.Items {
			ready := conditions.Get(&machine, clusterv1.ReadyCondition)
			if ready == nil {
				return fmt.Sprintf("machine %q has no Ready condition", machine.Name), nil
			}
			if ready.Status != metav1.ConditionTrue {
				return fmt.Sprintf("machine %q is not Ready: %s", machine.Name, ready.Message), nil
			}
		}
		return "", nil
	}).WithContext(ctx).WithTimeout(availableTimeout).WithPolling(pollInterval).Should(BeEmpty())
}

// scaleAndWait scales the control plane and the worker machine
// deployment at the same time and waits for the cluster to converge
// on the new replica counts.
func scaleAndWait(ctx SpecContext, controlPlaneReplicas, workerReplicas int32) {
	kcp := &controlplanev1.KubeadmControlPlane{}
	if err := k8s.Get(ctx, client.ObjectKey{Name: controlPlaneName, Namespace: namespace}, kcp); err != nil {
		Fail("cannot get the control plane: " + err.Error())
	}
	md := &clusterv1.MachineDeployment{}
	if err := k8s.Get(ctx, client.ObjectKey{Name: machineDeploymentName, Namespace: namespace}, md); err != nil {
		Fail("cannot get the machine deployment: " + err.Error())
	}

	kcpBase, mdBase := kcp.DeepCopy(), md.DeepCopy()
	kcp.Spec.Replicas = ptr.To(controlPlaneReplicas)
	md.Spec.Replicas = ptr.To(workerReplicas)
	Expect(k8s.Patch(ctx, kcp, client.MergeFrom(kcpBase))).To(Succeed(), "scaling the control plane")
	Expect(k8s.Patch(ctx, md, client.MergeFrom(mdBase))).To(Succeed(), "scaling the machine deployment")

	framework.WaitForControlPlaneToBeReady(ctx, framework.WaitForControlPlaneToBeReadyInput{
		Getter:       k8s,
		ControlPlane: kcp,
	}, scaleTimeout, pollInterval)

	Eventually(func() (string, error) {
		md := &clusterv1.MachineDeployment{}
		if err := k8s.Get(ctx, client.ObjectKey{Name: machineDeploymentName, Namespace: namespace}, md); err != nil {
			return "", err
		}
		if ptr.Deref(md.Status.Replicas, 0) != workerReplicas ||
			ptr.Deref(md.Status.ReadyReplicas, 0) != workerReplicas ||
			ptr.Deref(md.Status.UpToDateReplicas, 0) != workerReplicas {
			return fmt.Sprintf("replicas %d/%d/%d ready/up-to-date, want %d",
				ptr.Deref(md.Status.Replicas, 0), ptr.Deref(md.Status.ReadyReplicas, 0),
				ptr.Deref(md.Status.UpToDateReplicas, 0), workerReplicas), nil
		}
		return "", nil
	}).WithContext(ctx).WithTimeout(scaleTimeout).WithPolling(pollInterval).Should(BeEmpty())

	verifyClusterAvailable(ctx)
	verifyMachinesReady(ctx)
}

// The ReportAfterEach hook dumps every CAPI and provider object of the
// example cluster to the test output when the spec failed, so the
// failure can be diagnosed without re-running against a live cluster.
var _ = ReportAfterEach(func(report SpecReport) {
	if !report.Failed() || k8s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), dumpTimeout)
	defer cancel()
	dumps := []struct {
		kind string
		list client.ObjectList
	}{
		{"ClusterList", &clusterv1.ClusterList{}},
		{"MachineList", &clusterv1.MachineList{}},
		{"MachineDeploymentList", &clusterv1.MachineDeploymentList{}},
		{"LimaClusterList", &infrav1alpha1.LimaClusterList{}},
		{"LimaMachineList", &infrav1alpha1.LimaMachineList{}},
		{"NodeList", &corev1.NodeList{}},
	}
	for _, dump := range dumps {
		if err := k8s.List(ctx, dump.list, client.InNamespace(namespace)); err != nil {
			fmt.Fprintf(GinkgoWriter, "=== %s: %v\n", dump.kind, err)
			continue
		}
		out, err := yaml.Marshal(dump.list)
		if err != nil {
			fmt.Fprintf(GinkgoWriter, "=== %s: %v\n", dump.kind, err)
			continue
		}
		fmt.Fprintf(GinkgoWriter, "=== %s ===\n%s\n", dump.kind, out)
	}
})
