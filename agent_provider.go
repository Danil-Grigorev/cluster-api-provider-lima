package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"text/template"
	"time"

	"github.com/spf13/cobra"

	"github.com/Danil-Grigorev/cluster-api-provider-lima/controllers"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

const (
	providerOCIRepo     = "ghcr.io/danil-grigorev/cluster-api-provider-lima-provider-manifests"
	defaultNamespace    = "cali-system"
	providerFieldOwner  = "limactl-agent"
	agentSocketNodePath = "/mnt/lima-agent"
)

// version is the provider version stamped at link time; it doubles as the
// manifest bundle OCI tag. Untagged dev builds fall back to latest, the
// moving bundle tag.
var version = "latest"

//go:embed templates/infrastructureprovider.yaml
var providerTemplate string

// providerTmpl is the parsed embedded InfrastructureProvider template.
var providerTmpl = template.Must(template.New("infrastructureprovider").Parse(providerTemplate))

// providerOptions holds the limactl-agent install --provider flags.
type providerOptions struct {
	enabled   bool
	namespace string
}

// bindProviderFlags binds the --provider scaffolding flags onto cmd.
func bindProviderFlags(cmd *cobra.Command, p *providerOptions) {
	cmd.Flags().BoolVar(&p.enabled, "provider", false, "also scaffold the InfrastructureProvider CR with the agent socket env")
	cmd.Flags().StringVar(&p.namespace, "namespace", defaultNamespace, "namespace for the provider objects")
}

// scaffoldProvider renders the InfrastructureProvider template and applies it
// through the Kubernetes API, always wiring the agent over its Unix socket.
func (p *providerOptions) scaffoldProvider() error {
	probeAgentSocket(defaultSocketPath)

	data := struct {
		PodSocket  string
		NodeSocket string
		Version    string
		OCIRef     string
		Namespace  string
	}{
		PodSocket:  controllers.AgentSocketPath,
		NodeSocket: agentSocketNodePath,
		Version:    version,
		OCIRef:     fmt.Sprintf("%s:%s", providerOCIRepo, version),
		Namespace:  p.namespace,
	}

	manifests, err := renderManifest(data)
	if err != nil {
		return err
	}

	k8sClient, err := newKubeClient()
	if err != nil {
		return err
	}

	if err := applyManifest(context.Background(), k8sClient, p.namespace, manifests); err != nil {
		return err
	}

	fmt.Println("Applied InfrastructureProvider lima.")
	fmt.Println("Check with: kubectl get infrastructureprovider")

	return nil
}

// newKubeClient builds a controller-runtime client from the default kubeconfig.
func newKubeClient() (client.Client, error) {
	cfg := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), nil)

	restCfg, err := cfg.ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("building the kube client config: %w", err)
	}

	rawCfg, _ := cfg.RawConfig()
	fmt.Printf("Applying to kubeconfig context %q.\n", rawCfg.CurrentContext)

	k8sClient, err := client.New(restCfg, client.Options{})
	if err != nil {
		return nil, fmt.Errorf("creating the kube client: %w", err)
	}

	return k8sClient, nil
}

// applyManifest ensures the namespace exists and applies the rendered
// InfrastructureProvider manifest to it.
func applyManifest(ctx context.Context, k8sClient client.Client, namespace, manifests string) error {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}
	if err := k8sClient.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating the %s namespace: %w", namespace, err)
	}

	obj := &unstructured.Unstructured{}

	body, err := yaml.YAMLToJSON([]byte(manifests))
	if err != nil {
		return fmt.Errorf("converting the manifests to JSON: %w", err)
	}

	if err := json.Unmarshal(body, &obj.Object); err != nil {
		return fmt.Errorf("parsing the manifests: %w", err)
	}

	err = k8sClient.Apply(ctx, client.ApplyConfigurationFromUnstructured(obj), client.FieldOwner(providerFieldOwner), client.ForceOwnership)
	if err != nil {
		return fmt.Errorf("applying the %s %s: %w", obj.GetKind(), obj.GetName(), err)
	}

	return nil
}

// renderManifest renders the embedded InfrastructureProvider template.
func renderManifest(data any) (string, error) {
	out := &strings.Builder{}
	if err := providerTmpl.Execute(out, data); err != nil {
		return "", fmt.Errorf("rendering the provider template: %w", err)
	}

	return out.String(), nil
}

// probeAgentSocket warns when the agent socket does not answer, but proceeds:
// the agent may simply start later.
func probeAgentSocket(socketPath string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent/healthz", http.NoBody)
	if err != nil {
		warnAgent(socketPath, err)

		return
	}

	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		warnAgent(socketPath, err)

		return
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		warnAgent(socketPath, fmt.Errorf("unexpected status %s", resp.Status))
	}
}

// warnAgent reports an unreachable agent socket without failing the install.
func warnAgent(socketPath string, err error) {
	fmt.Printf("Warning: the limactl-agent socket at %s is not answering (%v); proceeding anyway.\n", socketPath, err)
}
