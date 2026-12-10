//go:build e2e

// Package e2e runs the provider against a deployed cluster: it applies
// the examples/cluster.yaml template (one control-plane machine and one
// worker machine), waits for the stack to reach the furthest state the
// current implementation can reach, then tears it all down. Run with
// "make e2e" (requires "make deploy" first).
//
// The reachable frontier with the current implementation:
//   - the Cluster reaches the Provisioned phase and the LimaCluster is
//     Ready/provisioned,
//   - the control-plane LimaMachine is Ready with a ProviderID and its
//     Lima instance is running on the host, and the machine status
//     carries the shared-network IP and the hostname as addresses,
//   - the worker machine stops at WaitingForControlPlaneInitialized:
//     the workload API endpoint is not exposed yet, so the control
//     plane never initializes and the worker VM is never created.
package e2e

import (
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
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/controllers"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/test/framework"
	"sigs.k8s.io/cluster-api/util/conditions"
	utilyaml "sigs.k8s.io/cluster-api/util/yaml"
)

const (
	clusterName    = "quick-start"
	namespace      = "default"
	controllerName = "controller-manager"
	controllerNS   = "cali-system"

	// instancePrefix is the prefix of every Lima instance this cluster
	// creates: instances are named <namespace>-<object name>.
	instancePrefix = namespace + "-" + clusterName + "-"

	// Budgets keep the whole suite within a few minutes. A cold run
	// (image download + boot + the node template's apt-get install of
	// kubelet/kubeadm) dominates, so the provision budget leaves
	// headroom for that.
	provisionTimeout = 8 * time.Minute
	deleteTimeout    = 150 * time.Second
	leftoverTimeout  = 60 * time.Second
	pollInterval     = 3 * time.Second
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
	It("provisions the example cluster to the reachable state and deletes it", func(ctx SpecContext) {
		deleteAndWaitForCluster(ctx)
		waitForHostClean(ctx)

		applyTemplate(ctx)

		By("reaching the Provisioned phase")
		framework.WaitForClusterToProvision(ctx, framework.WaitForClusterToProvisionInput{
			Getter:  k8s,
			Cluster: &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace}},
		}, provisionTimeout, pollInterval)

		By("marking the LimaCluster ready and provisioned")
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
			return "", nil
		}).WithContext(ctx).WithTimeout(provisionTimeout).WithPolling(pollInterval).Should(BeEmpty())

		By("creating exactly one control-plane and one worker machine")
		var cpMachine, workerMachine string
		Eventually(func() (string, error) {
			machines := &clusterv1.MachineList{}
			if err := k8s.List(ctx, machines, client.InNamespace(namespace),
				client.MatchingLabels{clusterv1.ClusterNameLabel: clusterName}); err != nil {
				return "", err
			}
			cp, worker := 0, 0
			for i := range machines.Items {
				m := &machines.Items[i]
				if _, ok := m.Labels[clusterv1.MachineControlPlaneLabel]; ok {
					cp++
					cpMachine = m.Name
				} else {
					worker++
					workerMachine = m.Name
				}
			}
			if cp != 1 || worker != 1 {
				return fmt.Sprintf("want 1 control-plane and 1 worker machine, got %d/%d", cp, worker), nil
			}
			return "", nil
		}).WithContext(ctx).WithTimeout(provisionTimeout).WithPolling(pollInterval).Should(BeEmpty())

		By("provisioning the control-plane Lima instance")
		Eventually(func() (string, error) {
			limaMachine := &infrav1alpha1.LimaMachine{}
			if err := k8s.Get(ctx, client.ObjectKey{Name: cpMachine, Namespace: namespace}, limaMachine); err != nil {
				return "", err
			}
			if c := conditions.Get(limaMachine, infrav1alpha1.ReadyCondition); c != nil && c.Reason == infrav1alpha1.ReasonOperationFailed {
				return "", StopTrying(fmt.Sprintf("lima operation failed: %s", c.Message))
			}
			if !conditions.IsTrue(limaMachine, infrav1alpha1.ReadyCondition) {
				return fmt.Sprintf("not ready: %+v", limaMachine.Status.Conditions), nil
			}
			wantProviderID := "lima://" + controllers.InstanceName(limaMachine)
			if limaMachine.Spec.ProviderID != wantProviderID {
				return fmt.Sprintf("providerID is %q, want %q", limaMachine.Spec.ProviderID, wantProviderID), nil
			}
			st, err := instanceStatus(wantProviderID[len("lima://"):])
			if err != nil {
				return "", err
			}
			if st == nil {
				return fmt.Sprintf("instance %q does not exist on the host", wantProviderID), nil
			}
			if !limactl.IsRunning(st.Instance) {
				return fmt.Sprintf("instance %q is not running (status: %v)", wantProviderID, st.Instance), nil
			}
			sharedIP, ok := st.NetworkIPs["shared"]
			if !ok || sharedIP == "" {
				return fmt.Sprintf("instance %q holds no address on the shared network: %v", wantProviderID, st.NetworkIPs), nil
			}
			var internalIP, internalDNS string
			for _, addr := range limaMachine.Status.Addresses {
				switch addr.Type {
				case clusterv1.MachineInternalIP:
					internalIP = addr.Address
				case clusterv1.MachineInternalDNS:
					internalDNS = addr.Address
				}
			}
			if internalIP != sharedIP {
				return fmt.Sprintf("status InternalIP is %q, want the shared-network address %q", internalIP, sharedIP), nil
			}
			if want := st.Instance.Hostname + ".internal"; internalDNS != want {
				return fmt.Sprintf("status InternalDNS is %q, want %q", internalDNS, want), nil
			}
			return "", nil
		}).WithContext(ctx).WithTimeout(provisionTimeout).WithPolling(pollInterval).Should(BeEmpty())

		By("parking the worker machine at WaitingForControlPlaneInitialized")
		// The workload API endpoint is a placeholder until the provider
		// exposes it, so the control plane never initializes and the
		// worker VM is deliberately not created. This is the furthest
		// state reachable with the current implementation.
		Eventually(func() (string, error) {
			limaMachine := &infrav1alpha1.LimaMachine{}
			if err := k8s.Get(ctx, client.ObjectKey{Name: workerMachine, Namespace: namespace}, limaMachine); err != nil {
				return "", err
			}
			c := conditions.Get(limaMachine, infrav1alpha1.ReadyCondition)
			if c == nil {
				return "no Ready condition yet", nil
			}
			if c.Reason != infrav1alpha1.ReasonWaitingForControlPlaneInitialized {
				return fmt.Sprintf("reason is %q, want %q", c.Reason, infrav1alpha1.ReasonWaitingForControlPlaneInitialized), nil
			}
			return "", nil
		}).WithContext(ctx).WithTimeout(provisionTimeout).WithPolling(pollInterval).Should(BeEmpty())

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
	for i := range objs {
		obj := &objs[i]
		Expect(k8s.Create(ctx, obj)).To(Succeed(), "creating %s %s", obj.GetKind(), obj.GetName())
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
		var leftovers []string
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
		port = "7788"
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
