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
	out, err := renderManifest(struct {
		PodSocket  string
		NodeSocket string
		Version    string
		OCIRef     string
		Namespace  string
	}{
		PodSocket:  "/var/run/lima-agent/agent.sock",
		NodeSocket: "/mnt/lima-agent",
		Version:    "v0.2.0",
		OCIRef:     "ghcr.io/danil-grigorev/cluster-api-provider-lima-provider-manifests:v0.2.0",
		Namespace:  "cali-system",
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"kind: InfrastructureProvider",
		"oci: ghcr.io/danil-grigorev/cluster-api-provider-lima-provider-manifests:v0.2.0",
		"namespace: cali-system",
		"name: manager",
		"- name: LIMA_AGENT_SOCKET",
		"value: /var/run/lima-agent/agent.sock",
		"mountPath: /var/run/lima-agent",
		"name: agent-socket",
		"hostPath:",
		"path: /mnt/lima-agent",
		"type: DirectoryOrCreate",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered manifests missing %q", want)
		}
	}

	if strings.Contains(out, "LIMA_AGENT_ENDPOINT") {
		t.Errorf("rendered manifests must not use the TCP endpoint: %s", out)
	}
}

func TestNewKubeClient(t *testing.T) {
	writeKubeconfig(t, kubeconfig([]string{"c1"}, "c1"))

	k8sClient, err := newKubeClient()
	if err != nil {
		t.Fatal(err)
	}

	if k8sClient == nil {
		t.Fatal("expected a client")
	}
}
