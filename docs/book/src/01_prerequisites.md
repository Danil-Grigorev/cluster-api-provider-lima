# Prerequisites

[[_TOC_]]

What you need on the host and in the management cluster before CALI
works. Everything else — the agent service, the provider CR, socket
mounts, guest DNS — is set up automatically by `install.sh`,
`limactl-agent install`, and the controller.

## Lima

`limactl` >= 2.0 on the host.

```sh
# macOS
brew install lima

# Linux: see https://lima-vm.io/docs/installation/
```

If you run `vmType: qemu` VMs, install qemu as well
(`brew install qemu` on macOS). The `vz` driver needs no external
binary. At install time the agent discovers `limactl` and the
host-arch `qemu-system-*` binary and bakes them into the service
unit — no PATH or wrapper setup on your side.

## Cluster API Operator

CALI is managed from OCI through the Cluster API Operator, so a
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
  --namespace capi-operator-system --create-namespace --wait
```

## Shared networking (qemu VMs only)

A `LimaCluster` load balancer attaches to the managed `lima:shared`
network when the VM type is qemu. That network needs a privileged
helper component that Lima does not install for you.

### macOS: socket_vmnet

Build `socket_vmnet` from source as root into `/opt/socket_vmnet`.
The Homebrew installation is not recommended by Lima: it only works
with password-less sudo, and `limactl sudoers` rejects a binary in a
user-writable location.

```sh
git clone https://github.com/lima-vm/socket_vmnet
cd socket_vmnet
# Replace with the latest release tag from
# https://github.com/lima-vm/socket_vmnet/releases
git checkout v1.2.2
make
sudo make PREFIX=/opt/socket_vmnet install.bin

limactl sudoers > etc_sudoers.d_lima
less etc_sudoers.d_lima  # verify that the file looks correct
sudo install -o root etc_sudoers.d_lima /etc/sudoers.d/lima
rm etc_sudoers.d_lima
```

The networks are defined in `~/.lima/_config/networks.yaml`; Lima
creates it with defaults on first use (`socketVMNet` pointing at
`/opt/socket_vmnet/bin/socket_vmnet`, `varRun` and `sudoers` paths,
and `group: admin`). Non-admin users must set `group` to a group
they belong to, and re-run `limactl sudoers` whenever the file
changes, or Lima refuses to start the networks.

### Linux: lima-privileged-net

The same shared/host/bridged networks are provided by
`lima-privileged-net`, a privileged helper that ships with Lima
(>= 2.3) and is installed to `<PREFIX>/libexec/lima/privileged/` by
`sudo make install`. It needs `dnsmasq` for DHCP and DNS:

```sh
# install dnsmasq with your package manager, then:
limactl sudoers > etc_sudoers.d_lima
less etc_sudoers.d_lima  # verify that the file looks correct
sudo install -o root -m 0440 etc_sudoers.d_lima /etc/sudoers.d/lima
rm etc_sudoers.d_lima
```

### vz driver: nothing to do

`vmType: vz` instances use the `vzNAT` network, which needs neither
`socket_vmnet` nor a sudoers file. If you only use `vz`, skip this
section entirely.

## What does NOT need setup

- **Socket mounts**: the controller embeds the load balancer config
  mount (9p, inotify) into the instance templates.
- **Guest DNS**: `.local` name resolution is provisioned into every
  instance automatically.
- **Agent autostart and PATH**: `limactl-agent install` registers the
  agent with the host service manager and fixes the service unit's
  PATH for qemu.
- **The provider CR**: `limactl-agent install --provider` scaffolds
  the `InfrastructureProvider` CR against your kubeconfig context.