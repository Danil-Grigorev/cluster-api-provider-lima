# cluster-api-provider-lima

[[_TOC_]]

CAPI infrastructure provider for Lima VMs. A host-side daemon,
limactl-agent, manages Lima over a Unix socket; same shape as CAPD with
Docker.

## Quickstart

A Cluster API management cluster must already exist; the provider
installs into whatever CAPI cluster you have. With the Cluster API
Operator installed, the provider is managed from OCI; no clusterctl.

`limactl-agent install --provider` applies the `InfrastructureProvider`
CR directly against the cluster from your current kubeconfig context;
no separate apply step. Creating a `LimaVMTemplate` is optional; sane
defaults work without one.

1. Run `install.sh`, then register the agent and apply the provider CR:

    ```sh
    curl -sSL https://raw.githubusercontent.com/Danil-Grigorev/cluster-api-provider-lima/main/install.sh | sh
    limactl-agent install --provider
    ```

1. The applied `InfrastructureProvider` CR:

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

1. Create the cluster resources and scale up. The full annotated
   topology lives in [example cluster](07_example_cluster.md).

Related chapters: [Prerequisites](01_prerequisites.md),
[Installation](03_installation.md),
[Architecture](02_architecture.md),
[Developer guide](04_developer.md),
[Networking](05_networking.md),
[VM templates](06_vm_templates.md),
[Example cluster](07_example_cluster.md).