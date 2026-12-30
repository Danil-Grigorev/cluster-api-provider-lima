# Networking

How CALI's VMs get onto the network, how the cluster load balancer is
reached, and how host-side clients talk to a workload cluster that lives
behind Lima's rootless networks.

## Managed networks

Lima instances attach to networks declared in their template's
[`networks:`](https://lima-vm.io/docs/config/network/) list. CALI declares networks per instance:

- **LimaMachine** (every workload node) joins only `user-v2`.
- **LimaCluster's load balancer** joins `user-v2` plus one host-dependent
  network:
  - The effective VM type is `spec.vmType` or, when unset, the host
    default.
  - For `qemu` the `shared` managed network is added.
  - For `vz` the `vzNAT` network is added instead.

```mermaid
flowchart TB
    subgraph INSTANCES["instances"]
        M["LimaMachine VM"]
        LB["<cluster>-lb VM"]
    end
    subgraph NETWORKS["host networks"]
        UV["user-v2<br/>rootless, built in"]
        SH["shared<br/>qemu only"]
        VZ["vzNAT<br/>vz only"]
    end
    M --> UV
    LB --> UV
    LB --> SH
    LB --> VZ
```

### Where the networks come from

- [`user-v2`](https://lima-vm.io/docs/config/network/user-v2/) is rootless and built in: Lima runs it in-process via
  gvisor-tap-vsock, per user, with no privileged helper.
- `shared` (and the other privileged [managed networks](https://lima-vm.io/docs/config/network/managed/)) are defined in
  `~/.lima/_config/networks.yaml` and need a privileged helper component:
  - [`socket_vmnet`](https://github.com/lima-vm/socket_vmnet) on macOS
  - [`lima-privileged-net`](https://lima-vm.io/docs/config/network/managed/linux/) on Linux

  Installing them is described below.
- [`vzNAT`](https://lima-vm.io/docs/config/network/vznat/) needs nothing: macOS provides DHCP for vz VMs on its own.

### Installing the privileged helpers

`shared` and the other privileged managed networks need a helper
component that Lima does not install for you.

#### macOS: socket_vmnet

Build `socket_vmnet` from source as root into `/opt/socket_vmnet`.
The Homebrew installation is not recommended by Lima: it only works
with password-less sudo, and `limactl sudoers` rejects a binary in a
user-writable location.

```sh
git clone https://github.com/lima-vm/socket_vmnet
cd socket_vmnet
# Replace with the latest release tag
git checkout v1.2.2
make
sudo make PREFIX=/opt/socket_vmnet install.bin

limactl sudoers > etc_sudoers.d_lima
less etc_sudoers.d_lima  # verify that the file looks correct
sudo install -o root etc_sudoers.d_lima /etc/sudoers.d/lima
rm etc_sudoers.d_lima
```

Use the latest [release tag](https://github.com/lima-vm/socket_vmnet/releases) in place of `v1.2.2`.

The networks are defined in `~/.lima/_config/networks.yaml`. Lima
creates it with defaults on first use (`socketVMNet` pointing at
`/opt/socket_vmnet/bin/socket_vmnet`, `varRun` and `sudoers` paths,
and `group: admin`). Non-admin users must set `group` to a group
they belong to, and re-run `limactl sudoers` whenever the file
changes, or Lima refuses to start the networks.

#### Linux: lima-privileged-net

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

#### vz driver: nothing to do

`vmType: vz` instances use the `vzNAT` network, which needs neither
`socket_vmnet` nor a sudoers file. If you only use `vz`, skip this
section.

### Address leases

Each instance gets an address on every network it joins, assigned by the
network's DHCP. The provider waits for the `user-v2` lease before
reporting a machine's addresses, then publishes every network IP as an
`InternalIP` and the instance hostname as an `InternalDNS` of
`<hostname>.internal`.

## The load balancer VM

Each CAPI cluster gets a dedicated HAProxy VM named
`<namespace>-<cluster>-lb`, for example `default-quick-start-lb`. It is
created and deleted with the `LimaCluster`.

The controller writes the HAProxy config — backends are the
control-plane VMs on port 6443 — into the VM, and HAProxy reloads
whenever the config changes. The published address lands on
`LimaCluster.status.loadBalancerAddress`.

## Guest DNS

The control plane endpoint published on the `LimaCluster` is the load
balancer's guest DNS name plus port 6443:

```
host: lima-<namespace>-<cluster>-lb.local
port: 6443
```

Every guest resolves this name: Lima's `user-v2` network maps each
instance hostname to its lease address under `<hostname>.internal`, and
CALI aliases the stable `.local` name onto it in every guest.

This matters because bootstrap and control plane providers issue certificates covering the cluster's `spec.controlPlaneEndpoint`. The endpoint is the load balancer's own guest DNS name, so kubelets resolve and validate it against the SANs.

## Reaching the cluster from the host

The published endpoint is the load balancer's mDNS name, and the
workload kubeconfig uses it as its server address, so clients on the
host resolve `lima-<namespace>-<cluster>-lb.local` as well. That
resolution goes through the host's mDNS resolver, not the guest-side
pieces above:

1. The guest advertises its hostname over mDNS. Lima turns on
   `systemd-resolved`'s mDNS inside every guest for this.
2. The host resolver answers `*.local`:
   - macOS: `mDNSResponder` is built in. Nothing to do.
   - Linux: no mDNS daemon by default. Install one (see below).

```mermaid
flowchart LR
    HOST["host client<br/>kubectl"] -->|"lima-ns-cluster-lb.local"| RES["mDNS resolver<br/>mDNSResponder (macOS)<br/>Avahi / systemd-resolved (Linux)"]
    RES --> LB["LB VM<br/>HAProxy"]
    LB -->|":6443"| CP["control-plane VMs"]
```

The host sees the advertisement on the `vzNAT` and `shared` networks.
`user-v2` carries no mDNS multicast, which is why guest-to-guest
lookups go through the interface DNS instead.

### Linux: install an mDNS resolver

```sh
# Debian / Ubuntu
sudo apt install avahi-daemon

# RHEL / Fedora
sudo dnf install avahi-daemon
```

`systemd-resolved` with mDNS enabled works instead: set
`MulticastDNS=yes` under `[Resolve]` in
`/etc/systemd/resolved.conf` and restart the service.

Inside pods none of this is needed: they resolve the endpoint through
the CoreDNS rewrite below, which never touches host mDNS.

## In-cluster resolution: Service, EndpointSlice, CoreDNS rewrite

The controller keeps three objects in sync so the endpoint resolves
inside the cluster without mDNS.

```mermaid
flowchart TB
    POD["pod client<br/>kubelet, bootstrap provider"] -->|"lima-ns-cluster-lb.local:6443"| DNS["CoreDNS<br/>rewrite regex"]
    DNS --> SVC["headless Service<br/>cali-system"]
    SVC --> SLICE["EndpointSlice<br/>one address: the LB lease"]
    SLICE --> LB["LB VM (HAProxy)<br/>leased address"]
    LB -->|":6443"| CP["control-plane VMs"]
    REC["LimaCluster controller"] -.keeps in sync.-> SVC
    REC -.keeps in sync.-> SLICE
    REC -.patches Corefile.-> DNS
```

The headless Service and its EndpointSlice are named after the load
balancer's hostname (`lima-<namespace>-<cluster>-lb`) in `cali-system`.
Example for the `quick-start` cluster in namespace `default` with a
`vzNAT` lease of `192.168.104.2`:

```yaml
apiVersion: v1
kind: Service
metadata:
  name: lima-default-quick-start-lb
  namespace: cali-system
  ownerReferences:
    - apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
      kind: LimaCluster
      name: quick-start
      uid: 9b1c2d3e-4f5a-6b7c-8d9e-0f1a2b3c4d5e
      controller: true
spec:
  clusterIP: None
  ports:
    - port: 6443
      protocol: TCP
```

```yaml
apiVersion: discovery.k8s.io/v1
kind: EndpointSlice
metadata:
  name: lima-default-quick-start-lb
  namespace: cali-system
  ownerReferences:
    - apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
      kind: LimaCluster
      name: quick-start
      uid: 9b1c2d3e-4f5a-6b7c-8d9e-0f1a2b3c4d5e
      controller: true
  labels:
    kubernetes.io/service-name: lima-default-quick-start-lb
addressType: IPv4
ports:
  - port: 6443
    protocol: TCP
endpoints:
  - addresses:
      - 192.168.104.2
```

A `rewrite` plugin is appended to the `.:53` server block of the
`kube-system/coredns` ConfigMap:

```
rewrite name regex ^lima-(.*)\.local\.?$ lima-{1}.cali-system.svc.cluster.local.
```

So `lima-default-quick-start-lb.local` rewrites to the Service, and
CoreDNS answers from the EndpointSlice — the LB VM's leased address.
The endpoint is the load balancer's own guest DNS name, so it matches
the control plane certificates' SANs (see [Guest DNS](#guest-dns)). Service and
EndpointSlice carry an owner reference to the LimaCluster, so they are removed with the cluster even if the explicit cleanup is missed. The rewrite rule goes with
the Corefile it was patched into.

Related: [Prerequisites](../01_getting_started/01_prerequisites.md),
[Architecture](01_architecture.md),
[VM templates](03_vm_templates.md),
[Example cluster](04_example_cluster.md).