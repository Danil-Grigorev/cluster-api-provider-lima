package main

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"text/template"
	"time"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

const (
	providerOCIRepo    = "ghcr.io/danil-grigorev/cluster-api-provider-lima-provider-manifests"
	defaultNamespace   = "cali-system"
	providerFieldOwner = "limactl-agent"
)

//go:embed templates/infrastructureprovider.yaml
var providerTemplate string

// providerOptions holds the limactl-agent install --provider flags.
type providerOptions struct {
	enabled   bool
	host      string
	port      string
	version   string
	namespace string
}

// bindProviderFlags binds the --provider scaffolding flags onto cmd.
func bindProviderFlags(cmd *cobra.Command, p *providerOptions) {
	cmd.Flags().BoolVar(&p.enabled, "provider", false, "also scaffold the InfrastructureProvider CR with the agent endpoint env")
	cmd.Flags().StringVar(&p.host, "host", "", "host of the running limactl-agent (default: localhost)")
	cmd.Flags().StringVar(&p.port, "port", "", "port of the running limactl-agent (default: 9785)")
	cmd.Flags().StringVar(&p.version, "version", "", "provider version to install (default: latest)")
	cmd.Flags().StringVar(&p.namespace, "namespace", defaultNamespace, "namespace for the provider objects")
}

// scaffoldProvider renders the InfrastructureProvider template and applies it
// through the Kubernetes API, prompting for any missing value on a TTY.
func (p *providerOptions) scaffoldProvider() error {
	interactive := isInteractive()

	host := p.host
	if host == "" {
		host = "localhost"
		if interactive {
			host = prompt(os.Stdin, "limactl-agent host", host)
		}
	}

	port := p.port
	if port == "" {
		port = "9785"
		if interactive {
			port = prompt(os.Stdin, "limactl-agent port", port)
		}
	}

	version := p.version
	if version == "" {
		version = "latest"
		if interactive {
			version = prompt(os.Stdin, "provider version", version)
		}
	}

	namespace := p.namespace
	if namespace == "" {
		namespace = defaultNamespace
		if interactive {
			namespace = prompt(os.Stdin, "namespace", namespace)
		}
	}

	endpoint := fmt.Sprintf("http://%s:%s", host, port)
	probeAgent(endpoint)

	data := struct {
		Endpoint  string
		Version   string
		OCIRef    string
		Namespace string
	}{
		Endpoint:  endpoint,
		Version:   version,
		OCIRef:    fmt.Sprintf("%s:%s", providerOCIRepo, version),
		Namespace: namespace,
	}

	manifests, err := renderManifests(data)
	if err != nil {
		return err
	}

	kubeContext, err := resolveKubeContext(interactive)
	if err != nil {
		return err
	}

	fmt.Printf("Applying to kubeconfig context %q.\n", kubeContext)

	k8sClient, err := newKubeClient(kubeContext)
	if err != nil {
		return err
	}

	if err := applyManifests(context.Background(), k8sClient, namespace, manifests); err != nil {
		return err
	}

	fmt.Println("Applied InfrastructureProvider lima.")
	fmt.Println("Check with: kubectl get infrastructureprovider")

	return nil
}

// resolveKubeContext picks the kubeconfig context to apply manifests to.
func resolveKubeContext(interactive bool) (string, error) {
	cfg, err := clientcmd.NewDefaultClientConfigLoadingRules().Load()
	if err != nil {
		return "", fmt.Errorf("loading the kubeconfig: %w", err)
	}

	if cfg.CurrentContext != "" {
		return cfg.CurrentContext, nil
	}

	contexts := []string{}
	for name := range cfg.Contexts {
		contexts = append(contexts, name)
	}

	sort.Strings(contexts)

	switch len(contexts) {
	case 0:
		return "", fmt.Errorf("no kubeconfig context found; set KUBECONFIG or connect to a cluster first")
	case 1:
		return contexts[0], nil
	}

	if !interactive {
		return "", fmt.Errorf("multiple kubeconfig contexts found; select one with kubectl config use-context")
	}

	fmt.Println("Multiple kubeconfig contexts found; which cluster?")

	for _, name := range contexts {
		fmt.Printf("  %s\n", name)
	}

	choice := prompt(os.Stdin, "context", "")
	for _, name := range contexts {
		if name == choice {
			return name, nil
		}
	}

	return "", fmt.Errorf("unknown kubeconfig context %q", choice)
}

// newKubeClient builds a controller-runtime client for the given context.
func newKubeClient(kubeContext string) (client.Client, error) {
	loading := clientcmd.NewDefaultClientConfigLoadingRules()
	overrides := &clientcmd.ConfigOverrides{CurrentContext: kubeContext}

	restCfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loading, overrides).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("building the kube client config: %w", err)
	}

	k8sClient, err := client.New(restCfg, client.Options{})
	if err != nil {
		return nil, fmt.Errorf("creating the kube client: %w", err)
	}

	return k8sClient, nil
}

// applyManifests ensures the namespace exists and applies the rendered
// InfrastructureProvider manifest to it.
func applyManifests(ctx context.Context, k8sClient client.Client, namespace, manifests string) error {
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

// renderManifests renders the embedded InfrastructureProvider template.
func renderManifests(data any) (string, error) {
	tmpl, err := template.New("manifests").Parse(providerTemplate)
	if err != nil {
		return "", fmt.Errorf("parsing the provider templates: %w", err)
	}

	out := &strings.Builder{}
	if err := tmpl.Execute(out, data); err != nil {
		return "", fmt.Errorf("rendering the provider templates: %w", err)
	}

	return out.String(), nil
}

// probeAgent warns when the agent endpoint does not answer, but proceeds:
// the agent may simply start later.
func probeAgent(endpoint string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/healthz", http.NoBody)
	if err != nil {
		warnAgent(endpoint, err)

		return
	}

	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		warnAgent(endpoint, err)

		return
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		warnAgent(endpoint, fmt.Errorf("unexpected status %s", resp.Status))
	}
}

// warnAgent reports an unreachable agent endpoint without failing the install.
func warnAgent(endpoint string, err error) {
	fmt.Printf("Warning: the limactl-agent at %s is not answering (%v); proceeding anyway.\n", endpoint, err)
}

// isInteractive reports whether stdin is a terminal.
func isInteractive() bool {
	info, err := os.Stdin.Stat()
	if err != nil {
		return false
	}

	return info.Mode()&os.ModeCharDevice != 0
}

// prompt asks for a value on a TTY, returning the default on empty input.
func prompt(f *os.File, label, def string) string {
	fmt.Printf("%s [%s]: ", label, def)

	line, _ := bufio.NewReader(f).ReadString('\n')
	line = strings.TrimSpace(line)

	if line == "" {
		return def
	}

	return line
}
