# Installation

Install the host-side agent and apply the provider CR in two commands:

1. Install `limactl-agent` on the host:

    ```sh
    curl -sSL https://raw.githubusercontent.com/Danil-Grigorev/cluster-api-provider-lima/main/install.sh | sh
    ```

2. Register the agent with the host service manager (autostart) and apply the provider CR against your kubeconfig context:

    ```sh
    limactl-agent install --provider
    ```

    `--provider` applies the [`InfrastructureProvider`](https://cluster-api-operator.sigs.k8s.io/user/concepts) CR below. It needs no configuration. The agent socket is wired by the bundle itself (see [Architecture](../02_concepts/01_architecture.md#overview)).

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

With the Cluster API Operator installed, the provider is then [managed from OCI](https://cluster-api-operator.sigs.k8s.io/topics/configuration/air-gapped-environtment#using-oci-artifact). No clusterctl.

Upgrade = bump `spec.version` in the applied CR.

qemu VMs additionally need qemu on the host. See [Prerequisites](01_prerequisites.md).

Related: [Introduction](../00_introduction.md),
[Prerequisites](01_prerequisites.md),
[Architecture](../02_concepts/01_architecture.md),
[Example cluster](../02_concepts/04_example_cluster.md).