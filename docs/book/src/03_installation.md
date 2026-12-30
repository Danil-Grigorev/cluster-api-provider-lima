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

Upgrade = bump `spec.version`. The applied CR pins `spec.version` and the OCI bundle tag to the same value: released binaries stamp the release tag, dev builds stamp the current git tag, falling back to the moving `latest` bundle tag when the tree is untagged.

At install time the agent discovers `limactl` (baked into the service unit as `--limactl`) and looks for the host-arch `qemu-system-*` binary; when found, its directory is prepended to the service unit's default `PATH` so the launchd-started daemon can spawn qemu VMs. Both are best-effort: when either is missing a warning is logged and the install proceeds. The `vz` driver needs no external binary. Without `qemu-system-*`, qemu VMs fail to start; install qemu (for example `brew install qemu`) or set `vmType: vz` in your LimaVMTemplate.