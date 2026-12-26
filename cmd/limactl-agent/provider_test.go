package main

import (
	"strings"
	"testing"
)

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
		"kind: Secret",
		"LIMA_AGENT_ENDPOINT: http://localhost:9785",
		"kind: InfrastructureProvider",
		"oci: ghcr.io/danil-grigorev/cluster-api-provider-lima-provider-manifests:v0.2.0",
		"namespace: cali-system",
		"---",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered manifests missing %q", want)
		}
	}
}
