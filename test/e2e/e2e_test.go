//go:build e2e

package e2e

import (
	"context"
	"fmt"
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
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl/adapter"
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

	instancePrefix = namespace + "-" + clusterName + "-"

	provisionTimeout      = 8 * time.Minute
	availableTimeout      = 20 * time.Minute
	scaleTimeout          = 15 * time.Minute
	deleteTimeout         = 12*time.Minute + 30*time.Second
	leftoverTimeout       = 11 * time.Minute
	leftoverDeleteTimeout = 2 * time.Minute
	pollInterval          = 3 * time.Second
	clusterctlConfigPath  = os.DevNull
)

var (
	scheme       = runtime.NewScheme()
	k8s          client.Client
	clusterProxy framework.ClusterProxy
)

func TestE2E(t *testing.T) {
	ctrl.SetLogger(zap.New(zap.UseDevMode(true)))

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
	if err := adapter.NewSocket(limactl.DefaultSocketPath).Healthz(ctx); err != nil {
		Fail("limactl-agent is not running; run 'make agent-start' first: " + err.Error())
	}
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

func waitClusterReady(ctx SpecContext, timeout time.Duration) {
	framework.WaitForClusterMachinesReady(ctx, framework.WaitForClusterMachinesReadyInput{
		GetLister:  k8s,
		NodeGetter: workloadClient(ctx),
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace}},
	}, timeout, pollInterval)
}

func workloadClient(ctx SpecContext) client.Client {
	return workloadKubeconfigClient(workloadRestConfig(ctx))
}

func workloadRestConfig(ctx SpecContext) *rest.Config {
	secret := &corev1.Secret{}
	Eventually(func() error {
		return k8s.Get(ctx, client.ObjectKey{Namespace: namespace, Name: clusterName + "-" + string(capiutilsecret.Kubeconfig) + "-no-proxy"}, secret)
	}).WithContext(ctx).WithTimeout(availableTimeout).WithPolling(pollInterval).Should(Succeed(), "the proxy-free kubeconfig secret is missing")

	f, err := os.CreateTemp("", "workload-kubeconfig-*")
	Expect(err).To(Succeed(), "creating a temp kubeconfig file")
	defer os.Remove(f.Name())
	_, err = f.Write(secret.Data[capiutilsecret.KubeconfigDataName])
	Expect(err).To(Succeed(), "writing the workload kubeconfig")
	Expect(f.Close()).To(Succeed())

	restConfig, err := clientcmd.BuildConfigFromFlags("", f.Name())
	Expect(err).To(Succeed(), "building the workload cluster rest config")
	return restConfig
}

func workloadKubeconfigClient(restConfig *rest.Config) client.Client {
	workload, err := client.New(restConfig, client.Options{Scheme: scheme})
	Expect(err).To(Succeed(), "creating the workload cluster client")
	return workload
}

func waitNoProxyAccess(ctx SpecContext) {
	restConfig := workloadRestConfig(ctx)
	Expect(restConfig.Proxy).To(BeNil(), "the proxy-free kubeconfig must not carry a proxy URL")
	Expect(restConfig.Host).To(ContainSubstring(".local"), "the endpoint must be the load balancer's .local address")

	workload := workloadKubeconfigClient(restConfig)
	Eventually(func() error {
		nodes := &corev1.NodeList{}
		return workload.List(ctx, nodes)
	}).WithContext(ctx).WithTimeout(provisionTimeout).WithPolling(pollInterval).Should(Succeed(), "the host cannot reach the workload API at %s", restConfig.Host)
}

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
