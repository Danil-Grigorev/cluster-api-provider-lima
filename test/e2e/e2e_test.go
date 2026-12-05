//go:build e2e

// Package e2e runs the provider against a deployed cluster: it
// provisions a LimaMachine through the controller and the host
// lima-agent, then deletes it. Run with "make e2e" (requires
// "make deploy" first).
package e2e

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/controllers"
	"sigs.k8s.io/cluster-api/util/conditions"
)

const (
	machineName      = "test-machine"
	machineNamespace = "default"
	controllerName   = "controller-manager"
	controllerNS     = "cali-system"

	// Budgets keep the whole suite within a few minutes. A cold run
	// (image download + boot) took ~72s on a CI runner, so the
	// provision budget leaves headroom for that.
	provisionTimeout = 4 * time.Minute
	deleteTimeout    = 150 * time.Second
	leftoverTimeout  = 20 * time.Second
	pollInterval     = 3 * time.Second
)

var (
	scheme  = runtime.NewScheme()
	k8s     client.Client
	key     = client.ObjectKey{Name: machineName, Namespace: machineNamespace}
	machine *infrav1alpha1.LimaMachine
)

func TestE2E(t *testing.T) {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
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

var _ = Describe("LimaMachine", func() {
	BeforeEach(func(ctx SpecContext) {
		deleteLeftover(ctx)

		memory := resource.MustParse("4Gi")
		disk := resource.MustParse("10Gi")
		machine = &infrav1alpha1.LimaMachine{
			ObjectMeta: metav1.ObjectMeta{Name: machineName, Namespace: machineNamespace},
			Spec: infrav1alpha1.LimaMachineSpec{
				Image: "default",
				Resources: infrav1alpha1.LimaMachineResources{
					CPUs:   2,
					Memory: &memory,
					Disk:   &disk,
				},
			},
		}
		Expect(k8s.Create(ctx, machine)).To(Succeed())
		DeferCleanup(cleanup)
	})

	It("provisions and deletes the Lima instance", func(ctx SpecContext) {
		Eventually(func() (bool, error) {
			if err := k8s.Get(ctx, key, machine); err != nil {
				return false, err
			}
			// A reported operation failure is terminal for this run:
			// stop immediately instead of waiting out the timeout.
			if c := conditions.Get(machine, infrav1alpha1.ReadyCondition); c != nil && c.Reason == infrav1alpha1.ReasonOperationFailed {
				return false, StopTrying(fmt.Sprintf("lima operation failed: %s", c.Message))
			}
			return conditions.IsTrue(machine, infrav1alpha1.ReadyCondition) && machine.Status.ProviderID != nil, nil
		}).WithContext(ctx).WithTimeout(provisionTimeout).WithPolling(pollInterval).Should(BeTrue(), "instance is not ready within %s", provisionTimeout)

		Expect(k8s.Delete(ctx, machine)).To(Succeed())
		// The finalizer is removed only after the host instance is
		// confirmed gone, so the machine disappearing proves cleanup.
		Eventually(func() bool {
			return errors.IsNotFound(k8s.Get(ctx, key, &infrav1alpha1.LimaMachine{
				ObjectMeta: metav1.ObjectMeta{Name: machineName, Namespace: machineNamespace},
			}))
		}).WithContext(ctx).WithTimeout(deleteTimeout).WithPolling(pollInterval).Should(BeTrue(), "deletion is stuck (finalizer not removed)")
	})
})

// deleteLeftover removes a machine left behind by an aborted run.
func deleteLeftover(ctx context.Context) {
	existing := &infrav1alpha1.LimaMachine{
		ObjectMeta: metav1.ObjectMeta{Name: machineName, Namespace: machineNamespace},
	}
	err := k8s.Get(ctx, key, existing)
	if err == nil {
		Expect(k8s.Delete(ctx, existing)).To(Succeed())
		Eventually(func() bool {
			return errors.IsNotFound(k8s.Get(ctx, key, &infrav1alpha1.LimaMachine{
				ObjectMeta: metav1.ObjectMeta{Name: machineName, Namespace: machineNamespace},
			}))
		}).WithTimeout(leftoverTimeout).WithPolling(pollInterval).Should(BeTrue(), "leftover %s is stuck deleting", machineName)
		return
	}
	Expect(errors.IsNotFound(err)).To(BeTrue())
}

// cleanup restores a clean state: diagnostics on failure, then removal
// of the machine and any host instance.
func cleanup() {
	if CurrentSpecReport().Failed() {
		dumpDiagnostics()
	}
	// Deliberately not the spec's SpecContext: cleanup must run to
	// completion even when the spec was interrupted or timed out.
	ctx := context.Background()
	m := &infrav1alpha1.LimaMachine{
		ObjectMeta: metav1.ObjectMeta{Name: machineName, Namespace: machineNamespace},
	}
	if err := k8s.Get(ctx, key, m); err == nil {
		_ = k8s.Delete(ctx, m)
	}
	_, _ = exec.Command("limactl", "delete", "--force", controllers.InstanceName(m)).CombinedOutput()
}

func dumpDiagnostics() {
	dump := func(name string, cmd *exec.Cmd) {
		out, err := cmd.CombinedOutput()
		fmt.Fprintf(GinkgoWriter, "--- %s ---\n%s\n", name, out)
		if err != nil {
			fmt.Fprintf(GinkgoWriter, "(%s: %v)\n", name, err)
		}
	}
	dump("limamachine", exec.Command("kubectl", "get", "limamachine", machineName, "-n", machineNamespace, "-o", "yaml"))
	dump("controller log", exec.Command("kubectl", "-n", controllerNS, "logs", "deploy/"+controllerName, "--tail=20"))
	dump("lima-agent log", exec.Command("tail", "-20", agentLogPath()))
	dump("lima instances", exec.Command("limactl", "list"))
}

func agentLogPath() string {
	if p := os.Getenv("LIMA_AGENT_LOG"); p != "" {
		return p
	}
	return filepath.Join("..", "..", "bin", "lima-agent.log")
}
