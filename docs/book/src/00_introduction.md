# cluster-api-provider-lima

[[_TOC_]]

CAPI infrastructure provider for Lima VMs. A host-side daemon,
limactl-agent, manages Lima over an endpoint — same shape as CAPD with
Docker.

## Quickstart

With the Cluster API Operator installed, the provider is managed from OCI;
no clusterctl.

1. Install the host-side agent and scaffold the provider:

    ```sh
    curl -sSL https://raw.githubusercontent.com/Danil-Grigorev/cluster-api-provider-lima/main/install.sh | sh
    limactl-agent install --provider
    ```

1. Apply the scaffolded `InfrastructureProvider` CR:

    ```yaml
    apiVersion: operator.cluster.x-k8s.io/v1alpha2
    kind: InfrastructureProvider
    metadata:
      name: lima
    spec:
      version: v0.2.0
      fetchConfig:
        oci: ghcr.io/danil-grigorev/cluster-api-provider-lima-provider-manifests:v0.2.0
    ```

1. Create `LimaCluster` and `LimaMachineTemplate` resources and scale up.

For installation details, see [Installation](02_installation.md); for the
design, see [Architecture](01_architecture.md); for local development, see
the [Developer guide](03_developer.md).