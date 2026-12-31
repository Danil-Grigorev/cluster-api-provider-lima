# Prerequisites

Install Lima and the Cluster API Operator before CALI. Qemu VMs also need the privileged network helper described in [Networking](../02_concepts/02_networking.md#installing-the-privileged-helpers).

## Lima

[`limactl`](https://lima-vm.io/docs/reference/limactl/) 2.0 or later on the host.

```sh
# macOS
brew install lima
```

On Linux, install Lima following the [Lima installation docs](https://lima-vm.io/docs/installation/).

For `vmType: qemu`, install qemu too (`brew install qemu` on macOS). The `vz` driver needs no external binary.

## Cluster API Operator

CALI is managed from OCI through the [Cluster API Operator](https://cluster-api-operator.sigs.k8s.io/). Install cert-manager and the operator with the kubeadm bootstrap and control plane providers used by the quickstart:

```sh
helm repo add capi-operator https://kubernetes-sigs.github.io/cluster-api-operator
helm repo add jetstack https://charts.jetstack.io --force-update
helm repo update

helm upgrade --install cert-manager jetstack/cert-manager \
  --namespace cert-manager --create-namespace \
  --set crds.enabled=true --wait --timeout 5m

helm upgrade --install capi-operator capi-operator/cluster-api-operator \
  --namespace capi-operator-system --create-namespace \
  --set core.cluster-api.enabled=true,bootstrap.kubeadm.enabled=true,controlPlane.kubeadm.enabled=true \
  --wait --timeout 5m
```

The `--set` values select core CAPI, kubeadm bootstrap, and kubeadm control plane. Replace them with the providers you need.

## Shared networking (qemu VMs only)

Qemu VMs attach the load balancer VM to `shared`, which requires a privileged helper. Install [`socket_vmnet`](https://github.com/lima-vm/socket_vmnet) on macOS or [`lima-privileged-net`](https://lima-vm.io/docs/config/network/managed/linux/) on Linux. `vmType: vz` uses `vzNAT` and needs neither helper. See [Networking: Installing the privileged helpers](../02_concepts/02_networking.md#installing-the-privileged-helpers).

## Setup provided by CALI

- **Guest DNS**: guests get `.local` name resolution through CALI's DNS provisioning. See [Networking: Guest DNS](../02_concepts/02_networking.md#guest-dns).
- **Agent autostart**: `limactl-agent install` registers the agent with the host service manager. See [Install and autostart](../02_concepts/05_install_and_autostart.md).
- **Provider CR**: `limactl-agent install --provider` applies it. See [Installation](02_installation.md).
