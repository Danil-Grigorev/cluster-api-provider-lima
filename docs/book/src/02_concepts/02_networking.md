# Networking

CALI attaches workload VMs to `user-v2` and gives each cluster load balancer a host-reachable network. Host clients use mDNS. Cluster clients use CoreDNS.

## Managed networks

```mermaid
flowchart TB
    subgraph INSTANCES["instances"]
        M[LimaMachine]
        LB[cluster-name-lb]
    end
    subgraph NETWORKS["host networks"]
        UV[user-v2]
        DEC{vmType}
        SH[shared]
        VZ[vzNAT]
    end
    M --> UV
    LB --> UV
    LB --> DEC
    DEC -->|qemu| SH
    DEC -->|vz| VZ
```

### Network sources

- [`user-v2`](https://lima-vm.io/docs/config/network/user-v2/) is built in and rootless. Lima runs it in-process with gvisor-tap-vsock.
- `shared` and other privileged [managed networks](https://lima-vm.io/docs/config/network/managed/) are defined in `~/.lima/_config/networks.yaml`. They require [`socket_vmnet`](https://github.com/lima-vm/socket_vmnet) on macOS or [`lima-privileged-net`](https://lima-vm.io/docs/config/network/managed/linux/) on Linux.
- [`vzNAT`](https://lima-vm.io/docs/config/network/vznat/) needs no privileged helper.

### Installing the privileged helpers

`shared` and other privileged managed networks need a helper before the first instance starts. Lima does not install it.

> **Warning:** The installation and sudoers commands below use `sudo` and write to system paths. Review them before running them.

#### macOS: socket_vmnet

Install the latest `socket_vmnet` release into `/opt/socket_vmnet` using [From binary](https://github.com/lima-vm/socket_vmnet#from-binary) in the upstream README.

> **Note:** Homebrew installation is not recommended by Lima. It requires password-less `sudo`, and `limactl sudoers` rejects a user-writable installation.

```bash
VERSION="$(curl -fsSL https://api.github.com/repos/lima-vm/socket_vmnet/releases/latest | jq -r .tag_name)"
FILE="socket_vmnet-${VERSION:1}-$(uname -m).tar.gz"

curl -OSL "https://github.com/lima-vm/socket_vmnet/releases/download/${VERSION}/${FILE}"
sudo tar Cxzvf / "${FILE}" opt/socket_vmnet
```

Generate and install the sudoers rules:

```sh
limactl sudoers > etc_sudoers.d_lima
less etc_sudoers.d_lima  # verify that the file looks correct
sudo install -o root -m 0440 etc_sudoers.d_lima /etc/sudoers.d/lima
rm etc_sudoers.d_lima
```

#### Linux: lima-privileged-net

Lima 2.3 or later provides `lima-privileged-net`. It requires `dnsmasq` and supports only QEMU.

1. Install `dnsmasq` with your package manager.
2. Install Lima with `sudo make install` using your chosen prefix. The helper is installed under `<PREFIX>/libexec/lima/privileged/`.
3. Generate and install the sudoers rules:

    ```sh
    limactl sudoers > etc_sudoers.d_lima
    less etc_sudoers.d_lima  # verify that the file looks correct
    sudo install -o root -m 0440 etc_sudoers.d_lima /etc/sudoers.d/lima
    rm etc_sudoers.d_lima
    ```

#### vz driver: nothing to do

`vmType: vz` uses `vzNAT`, which needs neither `socket_vmnet` nor a sudoers file. If you only use `vz`, skip the helper installation.

### Address leases

The provider waits for the `user-v2` lease before reporting a machine's addresses. It publishes every network IP as an `InternalIP` and the instance hostname as an `InternalDNS` of `<hostname>.internal`.

## The load balancer VM

Each CAPI cluster gets a dedicated HAProxy VM named `<namespace>-<cluster>-lb`, for example `default-quick-start-lb`. It is created and deleted with the `LimaCluster`.

The controller writes the HAProxy config with the control-plane VMs as backends on port 6443. HAProxy reloads when the config changes. The published address lands on `LimaCluster.status.loadBalancerAddress`.

## Guest DNS

The control plane endpoint is `lima-<namespace>-<cluster>-lb.local` on port 6443.

Lima's `user-v2` network maps instance hostnames to lease addresses under `<hostname>.internal`. CALI adds the stable `.local` alias in every guest. This lets bootstrap and control plane providers resolve the endpoint and validate it against the certificate SANs.

## Reaching the cluster from the host

The workload kubeconfig uses the same `.local` endpoint. Host clients resolve it through the host's mDNS resolver:

1. Guests advertise their hostnames over mDNS. Lima enables mDNS in `systemd-resolved` inside every guest.
2. The host resolver answers `*.local`:
   - macOS: `mDNSResponder` is built in.
   - Linux: install an mDNS resolver as described below or enable mDNS in `systemd-resolved`.

```mermaid
flowchart LR
    HOST[kubectl] -->|*.local| RES[mDNS resolver]
    RES --> LB[HAProxy]
    LB -->|:6443| CP[control plane]
```

The host sees advertisements on `vzNAT` and `shared`. `user-v2` does not carry mDNS multicast, so guest-to-guest lookups use interface DNS.

### Linux: install an mDNS resolver

```sh
# Debian / Ubuntu
sudo apt install avahi-daemon

# RHEL / Fedora
sudo dnf install avahi-daemon
```

Alternatively, set `MulticastDNS=yes` under `[Resolve]` in `/etc/systemd/resolved.conf` and restart `systemd-resolved`.

Pods use the CoreDNS rewrite below and do not use host mDNS.

## In-cluster resolution: Service, EndpointSlice, CoreDNS rewrite

The controller maintains a headless Service, an EndpointSlice, and a CoreDNS rewrite so the endpoint resolves without host mDNS.

```mermaid
flowchart TB
    POD[pods] -->|"*.local:6443"| DNS[CoreDNS]
    DNS --> SVC[headless Service]
    SVC --> SLICE[EndpointSlice]
    SLICE --> LB[HAProxy]
    LB -->|":6443"| CP[control plane]
    REC[LimaCluster controller] -.-> DNS
    REC -.-> SVC
    REC -.-> SLICE
```

The headless Service and its EndpointSlice are named after the load balancer's hostname (`lima-<namespace>-<cluster>-lb`) in `cali-system`. Example for the `quick-start` cluster in namespace `default` with a `vzNAT` lease of `192.168.104.2`:

```yaml
apiVersion: v1
kind: Service
metadata:
  name: lima-default-quick-start-lb
  namespace: cali-system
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

A `rewrite` plugin is appended to the `.:53` server block of the `kube-system/coredns` ConfigMap:

```text
rewrite name regex ^lima-(.*)\.local\.?$ lima-{1}.cali-system.svc.cluster.local.
```

This maps `lima-default-quick-start-lb.local` to `lima-default-quick-start-lb.cali-system.svc.cluster.local`. CoreDNS answers from the EndpointSlice with the LB VM's leased address. The name matches the control plane certificates' SANs. See [Guest DNS](#guest-dns).

> **Note:** The rewrite preserves the `.local` name expected by the control plane certificates.
