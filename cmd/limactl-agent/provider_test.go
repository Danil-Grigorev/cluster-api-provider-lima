package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func kubeconfig(contexts []string, current string) string {
	var b strings.Builder

	b.WriteString("apiVersion: v1\nkind: Config\nclusters:\n")

	for _, name := range contexts {
		fmt.Fprintf(&b, "- name: %s\n  cluster:\n    server: https://api.%s.example.com\n", name, name)
	}

	b.WriteString("contexts:\n")

	for _, name := range contexts {
		fmt.Fprintf(&b, "- name: %s\n  context:\n    cluster: %s\n    user: %s\n", name, name, name)
	}

	fmt.Fprintf(&b, "current-context: %s\n", current)
	b.WriteString("users:\n")

	for _, name := range contexts {
		fmt.Fprintf(&b, "- name: %s\n  user:\n    token: token\n", name)
	}

	return b.String()
}

func writeKubeconfig(t *testing.T, content string) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("KUBECONFIG", path)
}

func TestRenderManifests(t *testing.T) {
	out, err := renderManifests(struct {
		Endpoint  string
		Version   string
		OCIRef    string
		Namespace string
	}{
		Endpoint:  "http://localhost:9785",
		Version:   "v0.2.0",
		OCIRef:    "ghcr.io/danil-grigorev/cluster-api-provider-lima-provider-manifests:v0.2.0",
		Namespace: "cali-system",
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"kind: InfrastructureProvider",
		"oci: ghcr.io/danil-grigorev/cluster-api-provider-lima-provider-manifests:v0.2.0",
		"namespace: cali-system",
		"name: manager",
		"- name: LIMA_AGENT_ENDPOINT",
		"value: http://localhost:9785",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered manifests missing %q", want)
		}
	}
}

func TestResolveKubeContextCurrentContext(t *testing.T) {
	writeKubeconfig(t, kubeconfig([]string{"c1", "c2"}, "c2"))

	name, err := resolveKubeContext(false)
	if err != nil {
		t.Fatal(err)
	}

	if name != "c2" {
		t.Errorf("got context %q, want %q", name, "c2")
	}
}

func TestResolveKubeContextSingleContext(t *testing.T) {
	writeKubeconfig(t, kubeconfig([]string{"c1"}, ""))

	name, err := resolveKubeContext(false)
	if err != nil {
		t.Fatal(err)
	}

	if name != "c1" {
		t.Errorf("got context %q, want %q", name, "c1")
	}
}

func TestResolveKubeContextMultipleNonInteractive(t *testing.T) {
	writeKubeconfig(t, kubeconfig([]string{"c1", "c2"}, ""))

	if _, err := resolveKubeContext(false); err == nil {
		t.Fatal("expected an error with multiple contexts and no current context")
	}
}

func TestResolveKubeContextEmpty(t *testing.T) {
	writeKubeconfig(t, kubeconfig([]string{}, ""))

	if _, err := resolveKubeContext(false); err == nil {
		t.Fatal("expected an error with no contexts")
	}
}

func TestNewKubeClient(t *testing.T) {
	writeKubeconfig(t, kubeconfig([]string{"c1"}, "c1"))

	k8sClient, err := newKubeClient("c1")
	if err != nil {
		t.Fatal(err)
	}

	if k8sClient == nil {
		t.Fatal("expected a client")
	}
}
