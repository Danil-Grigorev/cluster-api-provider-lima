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
//     Lima instance is running on the host,
//   - the worker machine stops at WaitingForControlPlaneInitialized:
//     the workload API endpoint is not exposed yet, so the control
//     plane never initializes and the worker VM is never created.
package e2e

import (
	"bufio"
	"bytes"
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
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/controllers"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/test/framework"
	"sigs.k8s.io/cluster-api/util/conditions"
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
	// (image download + boot) took ~72s on a CI runner, so the
	// provision budget leaves headroom for that.
	provisionTimeout = 4 * time.Minute
	deleteTimeout    = 150 * time.Second
	leftoverTimeout  = 60 * time.Second
	pollInterval     = 3 * time.Second
)

var (
	scheme = runtime.NewScheme()
	k8s    client.Client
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
	deploy := &appsv1.Deployment{}
	if err := k8s.Get(ctx, client.ObjectKey{Name: controllerName, Namespace: controllerNS}, deploy); err != nil {
		Fail("controller is not deployed; run 'make deploy' first: " + err.Error())
	}
	port := os.Getenv("LIMA_AGENT_PORT")
	if port == "" {
		port = "7788"
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%s/healthz", port))
	if err != nil {
		Fail("lima-agent is not running; run 'make agent-start' first: " + err.Error())
	}
	defer resp.Body.Close()
})

var _ = Describe("examples/cluster.yaml", func() {
	It("provisions the example cluster to the reachable state and deletes it", func(ctx SpecContext) {
		// The suite owns the example cluster's objects in the default
		// namespace; clear anything a previous run (or a manual
		// "kubectl apply -f examples/cluster.yaml") left behind.
		deleteClusterObjects(ctx)
		waitForClusterGone(ctx)

		applyTemplate(ctx)

		By("reaching the Provisioned phase")
		Eventually(func() string {
			cluster := &clusterv1.Cluster{}
			if err := k8s.Get(ctx, client.ObjectKey{Name: clusterName, Namespace: namespace}, cluster); err != nil {
				return err.Error()
			}
			return cluster.Status.Phase
		}).WithContext(ctx).WithTimeout(provisionTimeout).WithPolling(pollInterval).
			Should(Equal(string(clusterv1.ClusterPhaseProvisioned)), "cluster phase is not Provisioned")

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

		By("deleting everything and confirming the host is clean")
		deleteClusterObjects(ctx)
		waitForClusterGone(ctx)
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
	for _, doc := range splitDocuments(data) {
		jsonDoc, err := yaml.YAMLToJSON(doc)
		if err != nil {
			Fail("invalid YAML in examples/cluster.yaml: " + err.Error())
		}
		var objMap map[string]interface{}
		if err := json.Unmarshal(jsonDoc, &objMap); err != nil {
			Fail("invalid JSON in examples/cluster.yaml: " + err.Error())
		}
		obj := &unstructured.Unstructured{Object: objMap}
		Expect(k8s.Create(ctx, obj)).To(Succeed(), "creating %s %s", obj.GetKind(), obj.GetName())
	}
}

// splitDocuments splits a multi-document YAML file on "---" separators.
func splitDocuments(data []byte) [][]byte {
	var docs [][]byte
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var current []byte
	flush := func() {
		if len(bytes.TrimSpace(current)) > 0 {
			docs = append(docs, current)
		}
		current = nil
	}
	for scanner.Scan() {
		line := scanner.Bytes()
		if bytes.Equal(bytes.TrimSpace(line), []byte("---")) {
			flush()
			continue
		}
		current = append(current, line...)
		current = append(current, '\n')
	}
	flush()
	return docs
}

// deleteClusterObjects deletes the template objects and everything the
// controllers created for them. Missing objects are not an error.
func deleteClusterObjects(ctx context.Context) {
	for _, obj := range []client.Object{
		&clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace}},
		&infrav1alpha1.LimaCluster{ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace}},
		&clusterv1.MachineDeployment{ObjectMeta: metav1.ObjectMeta{Name: clusterName + "-md-0", Namespace: namespace}},
		&infrav1alpha1.LimaMachineTemplate{ObjectMeta: metav1.ObjectMeta{Name: clusterName + "-control-plane", Namespace: namespace}},
		&infrav1alpha1.LimaMachineTemplate{ObjectMeta: metav1.ObjectMeta{Name: clusterName + "-worker", Namespace: namespace}},
		gvkObject("controlplane.cluster.x-k8s.io/v1beta2", "KubeadmControlPlane", clusterName+"-control-plane", namespace),
		gvkObject("bootstrap.cluster.x-k8s.io/v1beta2", "KubeadmConfigTemplate", clusterName+"-worker", namespace),
	} {
		deleteIfExists(ctx, obj)
	}
	// Controller-created objects (Machines, MachineSets, LimaMachines)
	// carry the cluster-name label; delete them explicitly instead of
	// relying on ownerReference cascades, which the LimaMachine
	// finalizer would stall behind VM deletion.
	for _, obj := range []client.Object{
		&clusterv1.Machine{},
		&clusterv1.MachineSet{},
		&infrav1alpha1.LimaMachine{},
	} {
		if err := k8s.DeleteAllOf(ctx, obj,
			client.InNamespace(namespace),
			client.MatchingLabels{clusterv1.ClusterNameLabel: clusterName},
		); err != nil {
			fmt.Fprintf(GinkgoWriter, "delete %T: %v\n", obj, err)
		}
	}
}

// waitForClusterGone waits until every object of the cluster — the
// template roots, the controller-created children, and the host Lima
// instances — is gone. Objects with finalizers (KCP, Machines,
// LimaMachines) take time to disappear, and the next run must not race
// their deletion with a create.
func waitForClusterGone(ctx context.Context) {
	Eventually(func() (string, error) {
		for _, obj := range []client.Object{
			&clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace}},
			&infrav1alpha1.LimaCluster{ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace}},
			&clusterv1.MachineDeployment{ObjectMeta: metav1.ObjectMeta{Name: clusterName + "-md-0", Namespace: namespace}},
			&infrav1alpha1.LimaMachineTemplate{ObjectMeta: metav1.ObjectMeta{Name: clusterName + "-control-plane", Namespace: namespace}},
			&infrav1alpha1.LimaMachineTemplate{ObjectMeta: metav1.ObjectMeta{Name: clusterName + "-worker", Namespace: namespace}},
			gvkObject("controlplane.cluster.x-k8s.io/v1beta2", "KubeadmControlPlane", clusterName+"-control-plane", namespace),
			gvkObject("bootstrap.cluster.x-k8s.io/v1beta2", "KubeadmConfigTemplate", clusterName+"-worker", namespace),
		} {
			if err := k8s.Get(ctx, client.ObjectKeyFromObject(obj), obj); err == nil {
				return fmt.Sprintf("%s %s still present", obj.GetObjectKind().GroupVersionKind().Kind, obj.GetName()), nil
			} else if !errors.IsNotFound(err) {
				return "", err
			}
		}
		machines := &infrav1alpha1.LimaMachineList{}
		if err := k8s.List(ctx, machines, client.InNamespace(namespace),
			client.MatchingLabels{clusterv1.ClusterNameLabel: clusterName}); err != nil {
			return "", err
		}
		if len(machines.Items) > 0 {
			var names []string
			for i := range machines.Items {
				names = append(names, machines.Items[i].Name)
			}
			return fmt.Sprintf("LimaMachines still present: %v", names), nil
		}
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
	}).WithTimeout(deleteTimeout).WithPolling(pollInterval).Should(BeEmpty(), "cluster teardown is stuck")
}

// deleteIfExists deletes the object when it exists; a missing object
// is not an error.
func deleteIfExists(ctx context.Context, obj client.Object) {
	key := client.ObjectKeyFromObject(obj)
	if err := k8s.Get(ctx, key, obj); err != nil {
		if !errors.IsNotFound(err) {
			fmt.Fprintf(GinkgoWriter, "get %s %s: %v\n", obj.GetObjectKind().GroupVersionKind().Kind, key, err)
		}
		return
	}
	if err := k8s.Delete(ctx, obj); err != nil && !errors.IsNotFound(err) {
		fmt.Fprintf(GinkgoWriter, "delete %s %s: %v\n", obj.GetObjectKind().GroupVersionKind().Kind, key, err)
	}
}

// gvkObject builds an unstructured object reference for a GVK that is
// not registered in the test scheme (KCP and KubeadmConfigTemplate live
// in separate modules).
func gvkObject(apiVersion, kind, name, namespace string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata": map[string]interface{}{
			"name":      name,
			"namespace": namespace,
		},
	}}
}

// instanceStatus queries the host lima-agent for one instance.
func instanceStatus(name string) (*limactl.InstanceStatus, error) {
	port := os.Getenv("LIMA_AGENT_PORT")
	if port == "" {
		port = "7788"
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%s/v1/instances/%s", port, name))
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
