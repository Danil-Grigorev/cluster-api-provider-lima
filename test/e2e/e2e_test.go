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
//     host-side lima-agent,
//   - the host reaches the workload API directly over the load
//     balancer's .local address through the proxy-free kubeconfig
//     sibling; the suite registers the endpoint name in the host's
//     /etc/hosts when the host serves no mDNS or DNS for guest names.
//   - the workers are scaled up to two replicas and back down to one,
//   - the control plane is scaled up to three replicas and back down
//     to one, with the cluster staying available throughout.
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/controllers"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/test/helpers"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/test/framework"
	capiutilsecret "sigs.k8s.io/cluster-api/util/secret"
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

	// Budgets keep the whole suite within a bounded window, leaving headroom
	// for the cold-run image download, boot and dnf install.
	provisionTimeout = 8 * time.Minute
	// Worker machines are gated on the control plane being initialized
	// before their instance starts, and their boot scripts install
	// kubelet/kubeadm and run kubeadm join. The chain (load balancer,
	// control plane, CAPI node detection, worker join) can take several
	// minutes on an emulated CI runner, so the budget covers all of
	// it plus the rollout accounting on top of the provision budget.
	availableTimeout = 20 * time.Minute
	// Scaling reuses the cached base image, but new instances still
	// boot and join; on emulated CI runners (qemu without KVM) the KCP
	// controller and machine creation can take several minutes, so the
	// budget covers the scaled-out machines plus that slack.
	scaleTimeout    = 15 * time.Minute
	deleteTimeout   = 12*time.Minute + 30*time.Second
	leftoverTimeout = 11 * time.Minute
	// leftoverDeleteTimeout bounds the wait for a leftover of a previous run to disappear.
	leftoverDeleteTimeout = 2 * time.Minute
	pollInterval          = 3 * time.Second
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
	ctrl.SetLogger(zap.New(zap.UseDevMode(true)))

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

		By("publishing the control plane endpoint")
		cluster := framework.GetClusterByName(ctx, framework.GetClusterByNameInput{
			Getter:    k8s,
			Name:      clusterName,
			Namespace: namespace,
		})
		Eventually(func(g Gomega) {
			limaCluster := &infrav1alpha1.LimaCluster{}
			g.Expect(k8s.Get(ctx, client.ObjectKey{Namespace: namespace, Name: cluster.Spec.InfrastructureRef.Name}, limaCluster)).To(Succeed(), "the LimaCluster of the example cluster is missing")
			g.Expect(limaCluster.Spec.ControlPlaneEndpoint.IsValid()).To(BeTrue(), "controlPlaneEndpoint is not published: %+v", limaCluster.Spec.ControlPlaneEndpoint)
			g.Expect(limaCluster.Spec.ControlPlaneEndpoint.Port).To(BeNumerically("==", 6443))
		}).WithContext(ctx).WithTimeout(provisionTimeout).WithPolling(pollInterval).Should(Succeed())
		By("making all cluster machines ready")
		waitClusterReady(ctx, availableTimeout)

		By("reaching the workload API from the host over the .local endpoint")
		waitNoProxyAccess(ctx)

		By("scaling the workers to two and back down to one")
		scaleWorkersAndWait(ctx, 2)
		scaleWorkersAndWait(ctx, 1)

		By("scaling the control plane to three and back down to one")
		scaleControlPlaneAndWait(ctx, 3)
		scaleControlPlaneAndWait(ctx, 1)

		By("deleting the cluster and confirming the host is clean")
		deleteAndWaitForCluster(ctx)
		waitForHostClean(ctx)
	})
})

// applyTemplate creates every object of examples/cluster.yaml, deleting
// and recreating leftovers of a previous run.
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
		createObject(ctx, &obj)
	}
}

// createObject creates obj, deleting and recreating a leftover of the same name from a previous run.
func createObject(ctx SpecContext, obj *unstructured.Unstructured) {
	err := k8s.Create(ctx, obj)
	if err == nil {
		return
	}
	if !errors.IsAlreadyExists(err) {
		Fail("creating " + obj.GetKind() + " " + obj.GetName() + ": " + err.Error())
	}

	name := obj.GetKind() + " " + obj.GetName()
	Expect(k8s.Delete(ctx, obj)).To(Succeed(), "deleting the leftover %s", name)
	Eventually(func() bool {
		gone := &unstructured.Unstructured{}
		gone.SetGroupVersionKind(obj.GroupVersionKind())
		gone.SetName(obj.GetName())
		gone.SetNamespace(obj.GetNamespace())
		return errors.IsNotFound(k8s.Get(ctx, client.ObjectKeyFromObject(gone), gone))
	}).WithContext(ctx).WithTimeout(leftoverDeleteTimeout).WithPolling(pollInterval).Should(BeTrue(), "the leftover %s is still present", name)
	Expect(k8s.Create(ctx, obj)).To(Succeed(), "recreating %s", name)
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

// waitClusterReady waits for every Machine of the cluster to have a
// Ready node in the workload cluster.
func waitClusterReady(ctx SpecContext, timeout time.Duration) {
	framework.WaitForClusterMachinesReady(ctx, framework.WaitForClusterMachinesReadyInput{
		GetLister:  k8s,
		NodeGetter: workloadClient(ctx),
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace}},
	}, timeout, pollInterval)
}

// workloadClient returns a client for the workload cluster API reached
// through the host-side lima-agent.
func workloadClient(ctx SpecContext) client.Client {
	secret := &corev1.Secret{}
	Eventually(func() error {
		return k8s.Get(ctx, client.ObjectKey{Namespace: namespace, Name: clusterName + "-" + string(capiutilsecret.Kubeconfig)}, secret)
	}).WithContext(ctx).WithTimeout(availableTimeout).WithPolling(pollInterval).Should(Succeed(), "the workload kubeconfig secret is missing")

	f, err := os.CreateTemp("", "workload-kubeconfig-*")
	Expect(err).To(Succeed(), "creating a temp kubeconfig file")
	defer os.Remove(f.Name())
	_, err = f.Write(secret.Data[capiutilsecret.KubeconfigDataName])
	Expect(err).To(Succeed(), "writing the workload kubeconfig")
	Expect(f.Close()).To(Succeed())

	restConfig, err := clientcmd.BuildConfigFromFlags("", f.Name())
	Expect(err).To(Succeed(), "building the workload cluster rest config")
	// The kubeconfig proxy URL only resolves inside the management cluster.
	proxyURL, err := url.Parse(agentURL(""))
	Expect(err).To(Succeed(), "parsing the agent endpoint")
	restConfig.Proxy = func(*http.Request) (*url.URL, error) { return proxyURL, nil }
	workload, err := client.New(restConfig, client.Options{Scheme: scheme})
	Expect(err).To(Succeed(), "creating the workload cluster client")
	return workload
}

// waitNoProxyAccess verifies that the host reaches the workload API
// directly through the proxy-free kubeconfig sibling, over the load
// balancer's .local address.
func waitNoProxyAccess(ctx SpecContext) {
	secret := &corev1.Secret{}
	Eventually(func() error {
		return k8s.Get(ctx, client.ObjectKey{Namespace: namespace, Name: clusterName + "-" + string(capiutilsecret.Kubeconfig) + "-no-proxy"}, secret)
	}).WithContext(ctx).WithTimeout(availableTimeout).WithPolling(pollInterval).Should(Succeed(), "the proxy-free kubeconfig secret is missing")

	f, err := os.CreateTemp("", "workload-kubeconfig-no-proxy-*")
	Expect(err).To(Succeed(), "creating a temp kubeconfig file")
	defer os.Remove(f.Name())
	_, err = f.Write(secret.Data[capiutilsecret.KubeconfigDataName])
	Expect(err).To(Succeed(), "writing the workload kubeconfig")
	Expect(f.Close()).To(Succeed())

	restConfig, err := clientcmd.BuildConfigFromFlags("", f.Name())
	Expect(err).To(Succeed(), "building the workload cluster rest config")
	Expect(restConfig.Proxy).To(BeNil(), "the proxy-free kubeconfig must not carry a proxy URL")
	Expect(restConfig.Host).To(ContainSubstring(".local"), "the endpoint must be the load balancer's .local address")

	cleanup := ensureEndpointResolution(ctx, restConfig)
	defer cleanup()

	workload, err := client.New(restConfig, client.Options{Scheme: scheme})
	Expect(err).To(Succeed(), "creating the workload cluster client")
	Eventually(func() error {
		nodes := &corev1.NodeList{}
		return workload.List(ctx, nodes)
	}).WithContext(ctx).WithTimeout(provisionTimeout).WithPolling(pollInterval).Should(Succeed(), "the host cannot reach the workload API at %s", restConfig.Host)
}

// ensureEndpointResolution makes the kubeconfig endpoint resolvable from
// the host: when the endpoint name does not resolve yet, it registers the
// load balancer's host-access address in /etc/hosts, because the CI runner
// serves no mDNS or DNS for Lima guest names. When the host has no
// passwordless sudo to do so, it rewrites the config to dial the address
// directly. It returns the cleanup of the registration.
func ensureEndpointResolution(ctx SpecContext, restConfig *rest.Config) func() {
	hostname := endpointHostname(restConfig.Host)
	if _, err := net.LookupHost(hostname); err == nil {
		return func() {}
	}

	ip := lbHostAccessIP(ctx, diagnosticsLBInstanceName())

	if err := addHostsEntry(ip, hostname); err != nil {
		log.Printf("e2e: cannot register %s in /etc/hosts (%v); reaching the endpoint by address %s instead", hostname, err, ip)
		restConfig.Host = net.JoinHostPort(ip, endpointPort(restConfig.Host))
		restConfig.TLSClientConfig.ServerName = hostname
		return func() {}
	}

	Eventually(func() error {
		_, err := net.LookupHost(hostname)
		return err
	}).WithContext(ctx).WithTimeout(time.Minute).WithPolling(pollInterval).Should(Succeed(), "the host cannot resolve the endpoint name %s", hostname)

	return func() { removeHostsEntry(ip, hostname) }
}

// lbHostAccessIP waits for the load balancer's host-access network address
// from the lima-agent.
func lbHostAccessIP(ctx SpecContext, lbName string) string {
	ip := ""
	Eventually(func() string {
		resp, err := http.Get(agentURL("/v1/instances/" + lbName))
		if err != nil {
			return ""
		}
		defer resp.Body.Close()
		status := limactl.InstanceStatus{}
		if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
			return ""
		}

		for _, name := range []string{limactl.VZNATNetworkName, limactl.SharedNetworkName} {
			if candidate, ok := status.NetworkIPs[name]; ok && candidate != "" {
				ip = candidate
				return ip
			}
		}
		return ""
	}).WithContext(ctx).WithTimeout(availableTimeout).WithPolling(pollInterval).ShouldNot(BeEmpty(), "the load balancer %q holds no host-access address", lbName)

	return ip
}

// addHostsEntry registers the endpoint name to the address in the host's
// /etc/hosts, idempotently.
func addHostsEntry(ip, hostname string) error {
	entry := ip + " " + hostname
	script := `grep -qxF "$1" /etc/hosts || echo "$1" >> /etc/hosts`
	out, err := exec.Command("sudo", "-n", "sh", "-c", script, "sh", entry).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}

	return nil
}

// removeHostsEntry removes the endpoint name registration from the host's
// /etc/hosts.
func removeHostsEntry(ip, hostname string) {
	entry := ip + " " + hostname
	script := `grep -vxF "$1" /etc/hosts > /etc/hosts.capl-tmp && cat /etc/hosts.capl-tmp > /etc/hosts && rm /etc/hosts.capl-tmp`
	out, err := exec.Command("sudo", "-n", "sh", "-c", script, "sh", entry).CombinedOutput()
	if err != nil {
		log.Printf("e2e: cannot remove %s from /etc/hosts: %v: %s", entry, err, strings.TrimSpace(string(out)))
	}
}

// endpointHostname returns the host name of a kubeconfig server field
// without its port.
func endpointHostname(host string) string {
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = u.Host
	}
	hostname, _, err := net.SplitHostPort(host)
	if err != nil {
		return host
	}
	return hostname
}

// endpointPort returns the port of a kubeconfig server field, defaulting
// to the API server port.
func endpointPort(host string) string {
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = u.Host
	}
	_, port, err := net.SplitHostPort(host)
	if err != nil {
		return "6443"
	}
	return port
}

// scaleControlPlaneAndWait scales the control plane through the cluster
// topology and waits for the control plane machines to exist and be ready.
func scaleControlPlaneAndWait(ctx SpecContext, replicas int32) {
	cluster := framework.GetClusterByName(ctx, framework.GetClusterByNameInput{
		Getter:    k8s,
		Name:      clusterName,
		Namespace: namespace,
	})
	clusterBase := cluster.DeepCopy()
	cluster.Spec.Topology.ControlPlane.Replicas = ptr.To(replicas)
	Expect(k8s.Patch(ctx, cluster, client.MergeFrom(clusterBase))).To(Succeed(), "scaling the control plane")

	kcp := framework.GetKubeadmControlPlaneByCluster(ctx, framework.GetKubeadmControlPlaneByClusterInput{
		Lister:      k8s,
		ClusterName: clusterName,
		Namespace:   namespace,
	})

	framework.ScaleAndWaitControlPlane(ctx, framework.ScaleAndWaitControlPlaneInput{
		ClusterProxy:        clusterProxy,
		Cluster:             cluster,
		ControlPlane:        kcp,
		Replicas:            replicas,
		WaitForControlPlane: []any{scaleTimeout, pollInterval},
	})

	framework.WaitForControlPlaneToBeReady(ctx, framework.WaitForControlPlaneToBeReadyInput{
		Getter:       k8s,
		ControlPlane: kcp,
	}, scaleTimeout, pollInterval)

	waitClusterReady(ctx, scaleTimeout)
}

// scaleWorkersAndWait scales the worker machine deployments through the
// cluster topology and waits for the cluster to converge on the new
// replica count.
func scaleWorkersAndWait(ctx SpecContext, replicas int32) {
	cluster := framework.GetClusterByName(ctx, framework.GetClusterByNameInput{
		Getter:    k8s,
		Name:      clusterName,
		Namespace: namespace,
	})

	framework.ScaleAndWaitMachineDeploymentTopology(ctx, framework.ScaleAndWaitMachineDeploymentTopologyInput{
		ClusterProxy:              clusterProxy,
		Cluster:                   cluster,
		Replicas:                  replicas,
		WaitForMachineDeployments: []any{scaleTimeout, pollInterval},
	})

	waitClusterReady(ctx, scaleTimeout)
}

const collectionTimeout = 20 * time.Minute

// The ReportAfterEach hook collects load balancer diagnostics and
// crust-gather archives of the management and workload clusters when the
// spec failed.
var _ = ReportAfterEach(func(report SpecReport) {
	if !report.Failed() || k8s == nil {
		return
	}
	helpers.RunDiagnostics(diagnosticsLBInstanceName())
	RegisterFailHandler(func(message string, _ ...int) {
		fmt.Fprintf(GinkgoWriter, "%s\n", message)
	})
	defer RegisterFailHandler(Fail)
	ctx, cancel := context.WithTimeout(context.Background(), collectionTimeout)
	defer cancel()
	helpers.RunArchiveCollection(ctx)
	helpers.RunChildArchiveCollection(ctx, namespace, clusterName)
})

// diagnosticsLBInstanceName resolves the load balancer instance name for
// the diagnostics dump: from the LimaCluster when it exists, from a host
// scan of leftover instances otherwise.
func diagnosticsLBInstanceName() string {
	cluster := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: clusterName}}
	if err := k8s.Get(context.Background(), client.ObjectKeyFromObject(cluster), cluster); err == nil {
		limaCluster := &infrav1alpha1.LimaCluster{}
		if err := k8s.Get(context.Background(), client.ObjectKey{Namespace: namespace, Name: cluster.Spec.InfrastructureRef.Name}, limaCluster); err == nil {
			return controllers.LBInstanceName(limaCluster)
		}
	}

	out, err := exec.Command("limactl", "list", "--quiet").CombinedOutput()
	if err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if strings.HasPrefix(line, instancePrefix) && strings.HasSuffix(line, "-lb") {
				return line
			}
		}
	}

	return controllers.LBInstanceName(&infrav1alpha1.LimaCluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: clusterName},
	})
}
