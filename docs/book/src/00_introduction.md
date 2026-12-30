# cluster-api-provider-lima

[[_TOC_]]

CAPI infrastructure provider for Lima VMs. A host-side daemon,
limactl-agent, manages Lima over an endpoint — same shape as CAPD with
Docker.

## Quickstart

A Cluster API management cluster must already exist — the provider
installs into whatever CAPI cluster you have. With the Cluster API
Operator installed, the provider is managed from OCI; no clusterctl.

`limactl-agent install --provider` applies the `InfrastructureProvider` CR directly
against the cluster from your current kubeconfig context — no separate apply step.
Creating a `LimaVMTemplate` is optional; sane defaults work without one.

1. Run `install.sh`, then apply the provider CR with `limactl-agent install --provider`:

    ```sh
    curl -sSL https://raw.githubusercontent.com/Danil-Grigorev/cluster-api-provider-lima/main/install.sh | sh
    limactl-agent install --provider
    ```

1. The `InfrastructureProvider` that gets applied looks like this:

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

For what you must install first, see [Prerequisites](01_prerequisites.md); for the
installation itself, see [Installation](03_installation.md); for the design, see
[Architecture](02_architecture.md); for local development, see the
[Developer guide](04_developer.md). For how VMs get networked and how template
CRs become instances, see [Networking](05_networking.md) and
[VM templates](06_vm_templates.md).