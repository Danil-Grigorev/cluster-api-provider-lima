# Installation

[[_TOC_]]

Install the host-side agent and apply the provider CR in two commands:

1. Install `limactl-agent` on the host:

    ```sh
    curl -sSL https://raw.githubusercontent.com/Danil-Grigorev/cluster-api-provider-lima/main/install.sh | sh
    ```

2. Register the agent with the host service manager (autostart) and apply the provider CR against your kubeconfig context:

    ```sh
    limactl-agent install --provider
    ```

    `--provider` applies the `InfrastructureProvider` CR. The CR needs no configuration: the agent socket is mounted by the provider bundle itself at the fixed path `/tmp/lima-agent/agent.sock`.

    ```yaml
    apiVersion: operator.cluster.x-k8s.io/v1alpha2
    kind: InfrastructureProvider
    metadata:
      name: lima
      namespace: cali-system
    spec:
      version: v0.2.0
      fetchConfig:
        oci: ghcr.io/danil-grigorev/cluster-api-provider-lima-provider-manifests:v0.2.0
    ```

3. Verify the CR applied:

    ```sh
    kubectl get infrastructureprovider
    ```

With the Cluster API Operator installed, the provider is then managed from OCI; no clusterctl.

Upgrade = bump `spec.version` in the applied CR.

qemu VMs need qemu installed on the host (for example `brew install qemu`); the `vz` driver needs no external binary. See [Prerequisites](01_prerequisites.md).