# Prerequisites

What you need on the host and in the management cluster before CALI
works. Everything else (the agent service, the provider CR, guest DNS) is set up automatically by `install.sh`,
`limactl-agent install`, and the controller.

## Lima

[`limactl`](https://lima-vm.io/docs/reference/limactl/) >= 2.0 on the host.

```sh
# macOS
brew install lima
```

On Linux, install Lima following the [Lima installation docs](https://lima-vm.io/docs/installation/).

If you run [`vmType: qemu`](https://lima-vm.io/docs/config/vmtype/qemu/) VMs, install qemu as well
(`brew install qemu` on macOS). The `vz` driver needs no external
binary.

## Cluster API Operator

CALI is managed from OCI through the [Cluster API Operator](https://cluster-api-operator.sigs.k8s.io/), so a
management cluster with `kubectl` and `helm` is required. Install
cert-manager and the operator:

```sh
helm repo add capi-operator https://kubernetes-sigs.github.io/cluster-api-operator
helm repo add jetstack https://charts.jetstack.io
helm repo update

helm upgrade --install cert-manager jetstack/cert-manager \
  --namespace cert-manager --create-namespace \
  --set crds.enabled=true --wait

helm upgrade --install capi-operator capi-operator/cluster-api-operator \
  --namespace capi-operator-system --create-namespace \
  --set core.cluster-api.enabled=true \
  --set bootstrap.kubeadm.enabled=true \
  --set controlPlane.kubeadm.enabled=true \
  --wait
```

The `--set` flags install the core CAPI components plus the kubeadm bootstrap and control plane providers, which the quickstart example uses. Swap them for whichever bootstrap/control plane providers you need.

## Shared networking (qemu VMs only)

qemu VMs attach the managed `shared` network to the load balancer VM, and that network needs a privileged helper component that Lima does not install for you ([`socket_vmnet`](https://github.com/lima-vm/socket_vmnet) on macOS, [`lima-privileged-net`](https://lima-vm.io/docs/config/network/managed/linux/) on Linux). `vmType: vz` uses `vzNAT` and needs nothing. See [Networking → Installing the privileged helpers](../02_concepts/02_networking.md#installing-the-privileged-helpers).

## What needs no setup

- **Guest DNS**: `.local` name resolution works in every instance out of the box. See [Networking → Guest DNS](../02_concepts/02_networking.md#guest-dns).
- **Agent autostart**: `limactl-agent install` registers the agent with the host service manager. See [Architecture → Install and autostart](../02_concepts/01_architecture.md#install-and-autostart).
- **The provider CR**: `limactl-agent install --provider` applies it for you. See [Installation](02_installation.md).

Related: [Introduction](../00_introduction.md),
[Installation](02_installation.md),
[Networking](../02_concepts/02_networking.md),
[VM templates](../02_concepts/03_vm_templates.md).