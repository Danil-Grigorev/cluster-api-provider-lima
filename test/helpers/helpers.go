// Package helpers contains test suite helpers.
package helpers

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/caarlos0/env/v11"
	. "github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
	capiutilsecret "sigs.k8s.io/cluster-api/util/secret"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart/loader"
	helmcli "helm.sh/helm/v3/pkg/cli"
	helmregistry "helm.sh/helm/v3/pkg/registry"
)

const (
	crustGatherChartName = "oci://ghcr.io/crust-gather/crust-gather"
	crustGatherReference = "%s:%s-%s-%s"

	// collectorNamespace is the namespace the crust-gather release is installed into.
	collectorNamespace = "default"

	// childReleaseName is the crust-gather release name of the workload
	// cluster collection.
	childReleaseName = "crust-gather-child"
)

var archiveReferenceSanitizer = strings.NewReplacer("&&", "-", "||", "-")

// archiveConfig is the environment-driven configuration of the collection.
type archiveConfig struct {
	RunName     string `env:"RUN_NAME"`
	Kubeconfig  string `env:"KUBECONFIG"`
	TestPackage string `env:"TEST_PACKAGE" envDefault:"e2e"`
	TestRunner  string `env:"TEST_RUNNER" envDefault:"ginkgo"`
	ArchiveRef  string `env:"ARCHIVE_REF" envDefault:"ghcr.io/danil-grigorev/lima-gather"`
	GitHubActor string `env:"GITHUB_ACTOR"`
	GitHubToken string `env:"GITHUB_TOKEN"`
}

// archivePlan parses the collection configuration and builds the archive
// reference; it reports false when collection is disabled.
func archivePlan(prefix []string) (archiveConfig, string, bool) {
	cfg, err := env.ParseAs[archiveConfig]()
	Expect(err).NotTo(HaveOccurred(), "failed to parse collection configuration")

	if cfg.RunName == "" {
		log.Print("RUN_NAME environment variable must be set to collect archive")
		return cfg, "", false
	}

	testPackage := archiveReferenceSanitizer.Replace(cmp.Or(cfg.TestPackage, cfg.TestRunner))
	runName := archiveReferenceSanitizer.Replace(cfg.RunName)
	reference := fmt.Sprintf(
		crustGatherReference,
		cfg.ArchiveRef,
		testPackage,
		runName,
		time.Now().UTC().Format("02012006150405"),
	)

	for _, prefix := range prefix {
		reference += "-" + prefix
	}

	return cfg, reference, true
}

// ociAuthValues builds the chart values carrying the optional OCI push
// credentials; without them the chart only gathers.
func ociAuthValues(cfg archiveConfig) map[string]interface{} {
	values := map[string]interface{}{}

	if cfg.GitHubActor != "" {
		values["username"] = cfg.GitHubActor
	}

	if cfg.GitHubToken != "" {
		values["password"] = cfg.GitHubToken
	}

	return values
}

// RunArchiveCollection collects the cluster state archive with crust-gather
// and pushes it to the OCI reference built from the environment variables.
func RunArchiveCollection(ctx context.Context, prefix ...string) {
	log.Print("Collecting debug archive")

	cfg, reference, ok := archivePlan(prefix)
	if !ok {
		return
	}

	kubeconfigPath := cmp.Or(cfg.Kubeconfig, clientcmd.RecommendedHomeFile)

	logMonitor, stopLogMonitor := startCrustGatherLogMonitor(ctx, kubeconfigPath)
	defer stopLogMonitor()

	log.Printf("collecting cluster archive: reference=%s", reference)

	values := ociAuthValues(cfg)
	values["reference"] = reference

	if err := installCrustGatherChart(ctx, kubeconfigPath, "crust-gather", values); err != nil {
		Expect(err).NotTo(HaveOccurred(), "failed to run crust gather for reference %s\n%s\n", reference, logMonitor.Snapshot())
	}

	log.Printf("archive collected successfully: reference=%s", reference)
}

// RunChildArchiveCollection collects the workload cluster state by
// installing crust-gather into the child cluster itself, through the
// kubeconfig stored in its CAPI kubeconfig secret. It is a no-op when the
// secret is absent.
func RunChildArchiveCollection(ctx context.Context, clusterNamespace, clusterName string) {
	log.Print("Collecting workload debug archive")

	cfg, reference, ok := archivePlan(nil)
	if !ok {
		return
	}

	kubeconfigPath := cmp.Or(cfg.Kubeconfig, clientcmd.RecommendedHomeFile)

	crClient, _, err := newClusterClient(kubeconfigPath)
	Expect(err).NotTo(HaveOccurred(), "failed to create client for the workload kubeconfig secret")

	clusterKey := client.ObjectKey{Namespace: clusterNamespace, Name: clusterName}

	secret, err := capiutilsecret.Get(ctx, crClient, clusterKey, capiutilsecret.Kubeconfig)
	if apierrors.IsNotFound(err) {
		log.Print("workload kubeconfig secret not found; skipping the workload archive collection")
		return
	}

	Expect(err).NotTo(HaveOccurred(), "failed to get the workload kubeconfig secret")

	childKubeconfig, ok := secret.Data[capiutilsecret.KubeconfigDataName]
	Expect(ok).To(BeTrue(), "workload kubeconfig secret carries no %q data key", capiutilsecret.KubeconfigDataName)

	childKubeconfigPath, err := writeTempKubeconfig(childKubeconfig)
	Expect(err).NotTo(HaveOccurred(), "failed to write the workload kubeconfig")

	defer func() { _ = os.Remove(childKubeconfigPath) }()

	childReference := reference + "-child"
	log.Printf("collecting workload cluster archive: reference=%s", childReference)

	values := ociAuthValues(cfg)
	values["reference"] = childReference

	if err := installCrustGatherChart(ctx, childKubeconfigPath, childReleaseName, values); err != nil {
		Expect(err).NotTo(HaveOccurred(), "failed to run crust gather for workload reference %s", childReference)
	}

	log.Printf("workload cluster archive collected successfully: reference=%s", childReference)
}

// writeTempKubeconfig writes the kubeconfig bytes into a temporary file and
// returns its path.
func writeTempKubeconfig(kubeconfig []byte) (string, error) {
	f, err := os.CreateTemp("", "lima-workload-kubeconfig-*")
	if err != nil {
		return "", err
	}

	defer func() { _ = f.Close() }()

	if _, err := f.Write(kubeconfig); err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}

	return f.Name(), nil
}

// installCrustGatherChart installs the crust-gather chart into the cluster
// of the kubeconfig as a one-shot job, after removing any release left over
// from a previous run.
func installCrustGatherChart(ctx context.Context, kubeconfigPath, releaseName string, values map[string]interface{}) error {
	helmEnv := helmcli.New()
	helmEnv.SetNamespace(collectorNamespace)

	helmFlags, ok := helmEnv.RESTClientGetter().(*genericclioptions.ConfigFlags)
	if !ok {
		return fmt.Errorf("failed to construct Helm REST client")
	}

	helmEnv.KubeConfig = kubeconfigPath

	helmConfigFlags := &genericclioptions.ConfigFlags{
		Namespace:    ptr.To(collectorNamespace),
		KubeConfig:   ptr.To(kubeconfigPath),
		WrapConfigFn: helmFlags.WrapConfigFn,
	}

	actionConfig := &action.Configuration{}
	if err := actionConfig.Init(helmConfigFlags, collectorNamespace, "secret", func(string, ...interface{}) {}); err != nil {
		return fmt.Errorf("failed to initialize Helm action configuration: %w", err)
	}

	registryClient, err := helmregistry.NewClient()
	if err != nil {
		return fmt.Errorf("failed to create Helm registry client: %w", err)
	}

	actionConfig.RegistryClient = registryClient

	uninstall := action.NewUninstall(actionConfig)
	_, _ = uninstall.Run(releaseName)

	install := action.NewInstall(actionConfig)
	install.Timeout = 15 * time.Minute
	install.ReleaseName = releaseName
	install.Namespace = collectorNamespace
	install.SetRegistryClient(registryClient)

	chartPath, err := install.LocateChart(crustGatherChartName, helmEnv)
	if err != nil {
		return fmt.Errorf("failed to locate crust gather chart: %w", err)
	}

	chart, err := loader.Load(chartPath)
	if err != nil {
		return fmt.Errorf("failed to load crust gather chart: %w", err)
	}

	if _, err := install.RunWithContext(ctx, chart, values); err != nil {
		return fmt.Errorf("failed to run collection: %w", err)
	}

	return nil
}

// newClusterClient builds the controller-runtime client and the clientset
// for the kubeconfig.
func newClusterClient(kubeconfigPath string) (client.Client, kubernetes.Interface, error) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, nil, fmt.Errorf("failed to register Kubernetes scheme: %w", err)
	}

	config, err := clientcmd.BuildConfigFromFlags("", kubeconfigPath)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to build kube config: %w", err)
	}

	crClient, err := client.New(config, client.Options{Scheme: scheme})
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create controller-runtime client: %w", err)
	}

	return crClient, kubernetes.NewForConfigOrDie(config), nil
}

type collectorLogMonitor struct {
	crClient  client.Client
	clientset kubernetes.Interface
	snapshot  atomic.Value
}

type collectorLogSnapshot struct {
	logs string
	err  error
}

// startCrustGatherLogMonitor tails the crust-gather job pod logs in the
// background so a failed collection can be reported with them.
func startCrustGatherLogMonitor(ctx context.Context, kubeconfigPath string) (*collectorLogMonitor, context.CancelFunc) {
	crClient, clientset, err := newClusterClient(kubeconfigPath)
	Expect(err).NotTo(HaveOccurred(), "failed to create controller-runtime client for crust-gather logs")

	ctx, cancel := context.WithCancel(ctx)
	logMonitor := &collectorLogMonitor{
		crClient:  crClient,
		clientset: clientset,
	}
	logMonitor.snapshot.Store(collectorLogSnapshot{})

	go logMonitor.run(ctx)

	return logMonitor, cancel
}

func (m *collectorLogMonitor) run(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		m.collect(ctx)

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *collectorLogMonitor) collect(ctx context.Context) {
	logs, err := m.fetchLatestLogs(ctx)
	if err != nil {
		snapshot := m.currentSnapshot()
		snapshot.err = err

		if logs != "" {
			snapshot.logs = logs
		}

		m.snapshot.Store(snapshot)

		return
	}

	m.snapshot.Store(collectorLogSnapshot{logs: logs})
}

func (m *collectorLogMonitor) currentSnapshot() collectorLogSnapshot {
	snapshot, ok := m.snapshot.Load().(collectorLogSnapshot)
	Expect(ok).To(BeTrue(), "failed to convert to collectorLogSnapshot")

	return snapshot
}

// Snapshot returns the last collected crust-gather pod logs, or the error
// that prevented collecting them.
func (m *collectorLogMonitor) Snapshot() string {
	snapshot := m.currentSnapshot()

	switch {
	case snapshot.logs != "" && snapshot.err != nil:
		return fmt.Sprintf("%s\nlog monitor error: %v", snapshot.logs, snapshot.err)
	case snapshot.logs != "":
		return snapshot.logs
	case snapshot.err != nil:
		return snapshot.err.Error()
	default:
		return "no crust-gather pod logs collected"
	}
}

func (m *collectorLogMonitor) fetchLatestLogs(ctx context.Context) (string, error) {
	pods := &corev1.PodList{}

	err := m.crClient.List(ctx, pods, client.MatchingLabels{"job-name": "crust-gather"})
	if err != nil {
		return "", fmt.Errorf("failed to list crust-gather job pods: %w", err)
	}

	if len(pods.Items) > 0 {
		return m.podLogs(ctx, pods.Items[0])
	}

	jobs := &batchv1.JobList{}
	if err := m.crClient.List(ctx, jobs); err != nil {
		return "", fmt.Errorf("no crust-gather job pods found and failed to list jobs across namespaces: %w", err)
	}

	jobInfos := []string{}
	for _, job := range jobs.Items {
		jobInfos = append(jobInfos, formatJobInfo(job))

		if !strings.Contains(job.Name, "crust-gather") {
			continue
		}

		jobPods := &corev1.PodList{}
		if err := m.crClient.List(ctx, jobPods,
			client.InNamespace(job.Namespace),
			client.MatchingLabels{"job-name": job.Name},
		); err != nil {
			return "", fmt.Errorf("failed to list pods for crust-gather-like job %s/%s: %w", job.Namespace, job.Name, err)
		}

		if len(jobPods.Items) == 0 {
			continue
		}

		return m.podLogs(ctx, jobPods.Items[0])
	}

	return "", fmt.Errorf("no crust-gather job pods found; jobs across all namespaces: %s", strings.Join(jobInfos, "; "))
}

func (m *collectorLogMonitor) podLogs(ctx context.Context, pod corev1.Pod) (string, error) {
	logs, err := getPodLogs(ctx, m.clientset, pod.Namespace, pod.Name, &corev1.PodLogOptions{
		TailLines: ptr.To(int64(20)),
	})
	if err != nil {
		return "", fmt.Errorf("failed to get logs for crust-gather pod %s: %w", pod.Name, err)
	}

	return string(logs), nil
}

func getPodLogs(ctx context.Context, clientset kubernetes.Interface, namespace, name string, options *corev1.PodLogOptions) ([]byte, error) {
	stream, err := clientset.CoreV1().Pods(namespace).GetLogs(name, options).Stream(ctx)
	if err != nil {
		return nil, err
	}

	defer func() { _ = stream.Close() }()

	return io.ReadAll(stream)
}

func formatJobInfo(job batchv1.Job) string {
	return fmt.Sprintf(
		"%s/%s(active=%d,succeeded=%d,failed=%d)",
		job.Namespace,
		job.Name,
		job.Status.Active,
		job.Status.Succeeded,
		job.Status.Failed,
	)
}

// diagnosticsDir is the repository-root logs directory the CI workflow
// uploads as an artifact; the test binary runs from the package directory.
const diagnosticsDir = "../logs"

// lbGuestSnapshotScript dumps the load balancer guest state: the config
// mount, the rendered config, the HAProxy services, and the listeners.
const lbGuestSnapshotScript = `echo "=== mounts ==="; mount | grep -E "capl|9p" || true
echo "=== /etc/capl ==="; ls -la /etc/capl/ || true
echo "=== haproxy.cfg ==="; cat /etc/capl/haproxy.cfg || true
echo "=== services ==="; systemctl status haproxy haproxy-reload.timer --no-pager || true
echo "=== journals ==="; journalctl -u haproxy -u haproxy-reload.service --no-pager | tail -n 50 || true
echo "=== listening ==="; ss -ltnp || true`

// RunDiagnostics writes the host- and guest-side load balancer state into
// the logs directory; it never fails the suite.
func RunDiagnostics(lbName string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	if err := os.MkdirAll(diagnosticsDir, 0o755); err != nil {
		log.Printf("diagnostics: cannot create the logs directory: %v", err)
		return
	}

	writeDiagnostic("lb-configs.txt", hostLBConfigs())
	writeDiagnostic("host-network.txt", runCommands(ctx,
		[]string{"ip", "-br", "addr"},
		[]string{"bridge", "link"},
		[]string{"ss", "-ltn"},
	))
	writeDiagnostic(fmt.Sprintf("lima-%s-lb-state.log", lbName), runCommands(ctx,
		[]string{"limactl", "shell", lbName, "--", "sudo", "sh", "-c", lbGuestSnapshotScript},
	))
}

// nodeGuestSnapshotScript dumps the workload-side runtime state of a node
// guest: the effective containerd config, the registry mirror configs, and
// the containerd and kubelet journals.
const nodeGuestSnapshotScript = `echo "=== containerd version ==="; containerd --version || true
echo "=== containerd config ==="; containerd config dump || true
echo "=== certs.d ==="; find /etc/containerd/certs.d -type f -exec sh -c 'echo "--- {} ---"; cat "{}"' \; || true
echo "=== cni conf ==="; ls -la /etc/cni/net.d || true
echo "=== journals ==="; journalctl -u containerd -u kubelet --no-pager | tail -n 100 || true
echo "=== containers ==="; crictl ps -a || true`

// RunNodeDiagnostics writes the workload-side state of every node guest of
// the cluster into the logs directory; it never fails the suite.
func RunNodeDiagnostics(prefix string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	for _, instance := range nodeInstances(prefix) {
		writeDiagnostic(fmt.Sprintf("lima-%s-node-state.log", instance), runCommands(ctx,
			[]string{"limactl", "shell", instance, "--", "sudo", "sh", "-c", nodeGuestSnapshotScript},
		))
	}
}

// nodeInstances lists the Lima instances whose names start with prefix,
// excluding the load balancer instances.
func nodeInstances(prefix string) []string {
	listCtx, listCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer listCancel()

	out, err := exec.CommandContext(listCtx, "limactl", "list", "--quiet").CombinedOutput()
	if err != nil {
		log.Printf("diagnostics: cannot list Lima instances: %v", err)
		return nil
	}

	instances := []string{}

	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" && strings.HasPrefix(line, prefix) && !strings.HasSuffix(line, "-lb") {
			instances = append(instances, line)
		}
	}

	return instances
}

// hostLBConfigs reads the host-side HAProxy config of every instance.
func hostLBConfigs() []byte {
	data := []byte{}

	matches, err := filepath.Glob(filepath.Join(limactl.LBConfigDir, "*", "haproxy.cfg"))
	if err != nil {
		log.Printf("diagnostics: cannot glob the load balancer configs: %v", err)
	}

	for _, path := range matches {
		cfg, err := os.ReadFile(path)
		if err != nil {
			data = append(data, fmt.Sprintf("=== %s ===\nerror: %v\n", path, err)...)
			continue
		}

		data = append(data, fmt.Sprintf("=== %s ===\n%s\n", filepath.Base(filepath.Dir(path)), cfg)...)
	}

	return data
}

// runCommands returns the combined output of each command, each with a
// 60s budget.
func runCommands(ctx context.Context, commands ...[]string) []byte {
	data := []byte{}

	for _, args := range commands {
		data = append(data, runCommand(ctx, args)...)
	}

	return data
}

const (
	// diagnosticCommandTimeout bounds a single diagnostic command.
	diagnosticCommandTimeout = 60 * time.Second

	// diagnosticPipeCloseDelay bounds how long cmd.Wait lingers on output pipes
	// still held by orphaned grandchildren after the process is killed.
	diagnosticPipeCloseDelay = 10 * time.Second
)

// runCommand runs one diagnostic command under a hard timeout: the process is
// killed when its context expires, and its output pipes are force-closed after
// a grace delay, so a hung child such as limactl shell cannot block the caller.
func runCommand(ctx context.Context, args []string) []byte {
	ctx, cancel := context.WithTimeout(ctx, diagnosticCommandTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.WaitDelay = diagnosticPipeCloseDelay

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Appendf(nil, "$ %s\nerror: %v\n%s\n", strings.Join(args, " "), err, out)
	}

	return fmt.Appendf(nil, "$ %s\n%s\n", strings.Join(args, " "), out)
}

// writeDiagnostic writes a diagnostic file and reports it.
func writeDiagnostic(name string, data []byte) {
	path := filepath.Join(diagnosticsDir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		log.Printf("diagnostics: cannot write %s: %v", path, err)
		return
	}

	log.Printf("diagnostics: wrote %s (%d bytes)", name, len(data))
}
