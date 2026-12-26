package main

import (
	"bufio"
	"context"
	_ "embed"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"text/template"
	"time"

	"github.com/spf13/cobra"
)

const (
	providerOCIRepo  = "ghcr.io/danil-grigorev/cluster-api-provider-lima-provider-manifests"
	defaultNamespace = "cali-system"
)

//go:embed templates/secret.yaml
var secretTemplate string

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
	cmd.Flags().BoolVar(&p.enabled, "provider", false, "also scaffold the Secret and InfrastructureProvider CR")
	cmd.Flags().StringVar(&p.host, "host", "", "host of the running limactl-agent (default: localhost)")
	cmd.Flags().StringVar(&p.port, "port", "", "port of the running limactl-agent (default: 9785)")
	cmd.Flags().StringVar(&p.version, "version", "", "provider version to install (default: latest)")
	cmd.Flags().StringVar(&p.namespace, "namespace", defaultNamespace, "namespace for the provider objects")
}

// scaffoldProvider renders the Secret and InfrastructureProvider templates
// and applies them with kubectl, prompting for any missing value on a TTY.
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

	kubeContext := resolveKubeContext(interactive)
	if kubeContext != "" {
		fmt.Printf("Applying to kubeconfig context %q.\n", kubeContext)
	} else {
		fmt.Println("Warning: no kubeconfig context resolved; kubectl apply will use its default.")
	}

	args := []string{"apply", "-f", "-"}
	if kubeContext != "" {
		args = append(args, "--context", kubeContext)
	}

	apply := exec.CommandContext(context.Background(), "kubectl", args...)
	apply.Stdin = strings.NewReader(manifests)
	apply.Stdout = os.Stdout
	apply.Stderr = os.Stderr

	if err := apply.Run(); err != nil {
		return fmt.Errorf("kubectl apply: %w", err)
	}

	fmt.Println("Applied Secret lima-vars and InfrastructureProvider lima.")
	fmt.Println("Check with: kubectl get infrastructureprovider")

	return nil
}

// resolveKubeContext picks the kubeconfig context to apply manifests to.
// It returns "" when none can be determined; kubectl then falls back to
// its own default and reports any problem itself.
func resolveKubeContext(interactive bool) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if out, err := exec.CommandContext(ctx, "kubectl", "config", "current-context").Output(); err == nil {
		if current := strings.TrimSpace(string(out)); current != "" {
			return current
		}
	}

	out, err := exec.CommandContext(ctx, "kubectl", "config", "get-contexts", "-o", "name").Output()
	if err != nil {
		return ""
	}

	contexts := []string{}

	names := strings.Split(string(out), "\n")

	for _, line := range names {
		if name := strings.TrimSpace(line); name != "" {
			contexts = append(contexts, name)
		}
	}

	switch len(contexts) {
	case 0:
		return ""
	case 1:
		return contexts[0]
	}

	if !interactive {
		return ""
	}

	fmt.Println("Multiple kubeconfig contexts found; which cluster?")

	for _, name := range contexts {
		fmt.Printf("  %s\n", name)
	}

	choice := prompt(os.Stdin, "context", "")

	for _, name := range contexts {
		if name == choice {
			return name
		}
	}

	return ""
}

// renderManifests renders the embedded templates into one multi-doc YAML.
func renderManifests(data any) (string, error) {
	tmpl, err := template.New("manifests").Parse(secretTemplate + "\n---\n" + providerTemplate)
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
