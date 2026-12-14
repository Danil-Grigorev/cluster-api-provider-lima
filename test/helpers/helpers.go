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
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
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

// RunArchiveCollection collects the cluster state archive with crust-gather
// and pushes it to the OCI reference built from the environment variables.
func RunArchiveCollection(ctx context.Context, prefix ...string) {
	log.Print("Collecting debug archive")

	cfg, err := env.ParseAs[archiveConfig]()
	Expect(err).NotTo(HaveOccurred(), "failed to parse collection configuration")

	if cfg.RunName == "" {
		log.Print("RUN_NAME environment variable must be set to collect archive")
		return
	}

	kubeconfigPath := cmp.Or(cfg.Kubeconfig, clientcmd.RecommendedHomeFile)
	helmEnv := helmcli.New()
	helmEnv.SetNamespace(collectorNamespace)
	helmFlags, ok := helmEnv.RESTClientGetter().(*genericclioptions.ConfigFlags)
	Expect(ok).To(BeTrue(), "failed to construct Helm REST client")
	helmEnv.KubeConfig = kubeconfigPath

	helmConfigFlags := &genericclioptions.ConfigFlags{
		Namespace:    ptr.To(collectorNamespace),
		KubeConfig:   ptr.To(kubeconfigPath),
		WrapConfigFn: helmFlags.WrapConfigFn,
	}
	actionConfig := &action.Configuration{}
	Expect(actionConfig.Init(helmConfigFlags, collectorNamespace, "secret", func(string, ...interface{}) {})).
		To(Succeed(), "failed to initialize Helm action configuration")

	registryClient, err := helmregistry.NewClient()
	Expect(err).NotTo(HaveOccurred(), "failed to create Helm registry client")
	actionConfig.RegistryClient = registryClient

	// A release left over from a previous failed run blocks a new install.
	uninstall := action.NewUninstall(actionConfig)
	_, _ = uninstall.Run("crust-gather")

	install := action.NewInstall(actionConfig)
	install.Timeout = 15 * time.Minute
	install.ReleaseName = "crust-gather"
	install.Namespace = collectorNamespace
	install.SetRegistryClient(registryClient)

	chartPath, err := install.LocateChart(crustGatherChartName, helmEnv)
	Expect(err).NotTo(HaveOccurred(), "failed to locate crust gather chart")
	chart, err := loader.Load(chartPath)
	Expect(err).NotTo(HaveOccurred(), "failed to load crust gather chart")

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

	log.Printf("collecting cluster archive: reference=%s", reference)

	logMonitor, stopLogMonitor := startCrustGatherLogMonitor(ctx, kubeconfigPath)
	defer stopLogMonitor()

	values := map[string]interface{}{"reference": reference}
	// Push credentials are optional; without them the chart only gathers.
	if cfg.GitHubActor != "" {
		values["username"] = cfg.GitHubActor
	}
	if cfg.GitHubToken != "" {
		values["password"] = cfg.GitHubToken
	}

	if _, err = install.RunWithContext(ctx, chart, values); err != nil {
		log.Printf("failed to run collection: %v", err)
		Expect(err).NotTo(HaveOccurred(), "failed to run crust gather for reference %s\n%s\n", reference, logMonitor.Snapshot())
	}

	log.Printf("archive collected successfully: reference=%s", reference)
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
	scheme := runtime.NewScheme()
	Expect(clientgoscheme.AddToScheme(scheme)).To(Succeed(), "failed to register Kubernetes scheme for crust-gather logs")

	config, err := clientcmd.BuildConfigFromFlags("", kubeconfigPath)
	Expect(err).NotTo(HaveOccurred(), "failed to build kube config for crust-gather pod logs")

	crClient, err := client.New(config, client.Options{Scheme: scheme})
	Expect(err).NotTo(HaveOccurred(), "failed to create controller-runtime client for crust-gather logs")

	ctx, cancel := context.WithCancel(ctx)
	logMonitor := &collectorLogMonitor{
		crClient:  crClient,
		clientset: kubernetes.NewForConfigOrDie(config),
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
		ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		out, err := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
		cancel()
		if err != nil {
			data = append(data, fmt.Appendf(nil, "$ %s\nerror: %v\n%s\n", strings.Join(args, " "), err, out)...)
			continue
		}
		data = append(data, fmt.Appendf(nil, "$ %s\n%s\n", strings.Join(args, " "), out)...)
	}
	return data
}

// writeDiagnostic writes a diagnostic file and reports it.
func writeDiagnostic(name string, data []byte) {
	path := filepath.Join(diagnosticsDir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		log.Printf("diagnostics: cannot write %s: %v", path, err)
		return
	}
	log.Printf("diagnostics: wrote %s (%d bytes)", path, len(data))
}
