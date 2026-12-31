# Installation

Install the host-side agent, apply the provider CR, and verify it:

1. Install `limactl-agent` on the host:

    ```sh
    curl -sSL https://raw.githubusercontent.com/Danil-Grigorev/cluster-api-provider-lima/main/install.sh | sh
    ```

2. Register the agent with the host service manager and apply the provider CR against your kubeconfig context:

    ```sh
    limactl-agent install --provider
    ```

    `--provider` applies the [`InfrastructureProvider`](https://cluster-api-operator.sigs.k8s.io/user/concepts) CR with the agent's compiled version and OCI bundle. The provider bundle mounts the agent socket. See [Architecture](../02_concepts/01_architecture.md#overview).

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

The operator fetches provider components from OCI. `clusterctl` is not required. See [OCI configuration](https://cluster-api-operator.sigs.k8s.io/topics/configuration/air-gapped-environtment#using-oci-artifact).

Upgrade by changing `spec.version` in the applied CR.

Qemu VMs additionally need qemu on the host. See [Prerequisites](01_prerequisites.md).
