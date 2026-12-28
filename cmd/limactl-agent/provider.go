package main

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"text/template"
	"time"

	"github.com/AlecAivazis/survey/v2"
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
	host      string
	port      string
	namespace string
}

// bindProviderFlags binds the --provider scaffolding flags onto cmd.
func bindProviderFlags(cmd *cobra.Command, p *providerOptions) {
	cmd.Flags().BoolVar(&p.enabled, "provider", false, "also scaffold the InfrastructureProvider CR with the agent endpoint env")
	cmd.Flags().StringVar(&p.host, "host", "", "host of the running limactl-agent (default: derived from --listen)")
	cmd.Flags().StringVar(&p.port, "port", "", "port of the running limactl-agent (default: derived from --listen)")
	cmd.Flags().StringVar(&p.namespace, "namespace", defaultNamespace, "namespace for the provider objects")
}

// scaffoldProvider renders the InfrastructureProvider template and applies it
// through the Kubernetes API. The endpoint defaults to the agent's listen
// address, prompting for any missing value on a TTY.
func (p *providerOptions) scaffoldProvider(listen string) error {
	interactive := isInteractive()

	listenHost, listenPort, _ := net.SplitHostPort(listen)

	host := p.host
	if host == "" {
		host = cmp.Or(concreteHost(listenHost), "localhost")
	}

	if interactive && p.host == "" {
		host = ask("limactl-agent host", host)
	}

	port := p.port
	if port == "" {
		port = cmp.Or(listenPort, "9785")
	}

	if interactive && p.port == "" {
		port = ask("limactl-agent port", port)
	}

	namespace := p.namespace

	endpoint := "http://" + net.JoinHostPort(host, port)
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

	manifests, err := renderManifest(data)
	if err != nil {
		return err
	}

	k8sClient, err := newKubeClient()
	if err != nil {
		return err
	}

	if err := applyManifest(context.Background(), k8sClient, namespace, manifests); err != nil {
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

// concreteHost returns the host when it names a real interface, or "" when
// the listen address binds a wildcard.
func concreteHost(host string) string {
	switch host {
	case "", "0.0.0.0", "::", "*":
		return ""
	}

	return host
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

// ask prompts for a value on a TTY, falling back to the default.
func ask(label, def string) string {
	var value string
	if err := survey.AskOne(&survey.Input{Message: label, Default: def}, &value); err != nil {
		return def
	}

	return cmp.Or(value, def)
}
