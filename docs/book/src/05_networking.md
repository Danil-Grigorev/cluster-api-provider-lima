# Networking

[[_TOC_]]

How CALI's VMs get onto the network, how the cluster load balancer is
reached, and how host-side clients talk to a workload cluster that lives
behind Lima's rootless networks.

## Managed networks

Lima instances attach to networks declared in their template's
`networks:` list. CALI declares networks per instance through
`StartRequest.Networks` (`cloud/limactl/api.go`); the agent injects them
into the template as a yq expression (`.networks = ...` in
`createInstance`, `cmd/limactl-agent/main.go`) before calling
`limactl start`.

Two kinds of instance get networks, with different sets:

- **LimaMachine** (every workload node) joins only `user-v2`
  (`controllers/limamachine_controller.go`, `createInstance`).
- **LimaCluster's load balancer** joins `user-v2` plus one host-dependent
  network (`controllers/limacluster_controller.go`, `lbNetworks`):
  - The effective VM type is `spec.vmType` or, when unset, the host
    default reported by the agent as `InstanceStatus.HostVMType`.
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

The names live in `cloud/limactl/limactl.go`: `UserV2NetworkName`
(`user-v2`, Lima's built-in rootless network), `SharedNetworkName`
(`shared`), `VZNATNetworkName` (`vzNAT`).

### Where the networks come from

- `user-v2` is rootless and built in: Lima runs it in-process via
  gvisor-tap-vsock, per user, with no privileged helper.
- `shared` (and the other privileged managed networks) are defined in
  `~/.lima/_config/networks.yaml` and need a privileged helper component:
  - `socket_vmnet` on macOS
  - `lima-privileged-net` on Linux

  Installing those is a host prerequisite; see
  [Prerequisites](01_prerequisites.md).
- `vzNAT` needs nothing: macOS provides DHCP for vz VMs on its own.

### Address leases

`GET /v1/instances/{name}` reports `NetworkIPs`: the address leased to
the instance on each of its networks. The agent resolves them differently
per network type (`cmd/limactl-agent/main.go`):

- `user-v2`: leases from the usernet client
  (`usernet.NewClientByName(name).Leases`), matched by MAC.
- privileged managed networks: the dnsmasq lease file under the network
  config's `varRun` path (`managedNetworkIP`).
- `vzNAT`: the macOS system DHCP lease file `/var/db/dhcpd_leases`
  (`systemDHCPNetworkIP`).

The `LimaMachine` reconciler requires a `user-v2` lease before reporting
addresses; it then publishes every network IP as an `InternalIP` plus the
instance hostname as an `InternalDNS` of `<hostname>.internal`
(`machineAddresses`, `controllers/limamachine_controller.go`).

## The load balancer VM

Each CAPI cluster gets a dedicated HAProxy VM, created and deleted with
the `LimaCluster` (`controllers/limacluster_controller.go`):

- Instance name: `<namespace>-<cluster>-lb`, sanitized by
  `SanitizeInstanceName` (`cloud/limactl/name.go`), e.g.
  `default-quick-start-lb`.
- Base template `template:_images/ubuntu-lts`, 5 GiB disk
  (`lbDiskGiB`), one mount of the host config directory
  (`lbTemplateYAML`).
- Created with `Flavor: FlavorLB` (`cloud/limactl/api.go`):
  - The agent appends `cmd/limactl-agent/scripts/lb-provision.sh`.
  - The script installs HAProxy in the guest and wires its config to
    the mounted directory.

The controller renders the HAProxy config from the control-plane
machines' internal IPs (`lbConfig` / `renderHaproxyConfig`; the template
lives in `internal/loadbalancer/config.go`), and writes it via
`PUT /v1/instances/{name}/lb-config`. The agent stores it at
`/tmp/capl/<instance>/haproxy.cfg` (`cloud/limactl/limactl.go`,
`LBConfigDir`), which is 9p-mounted into the guest at `/etc/capl` with
`cache: "none"` and `mountInotify`. A guest systemd timer checks the
config's checksum and reloads HAProxy when it changes
(`lb-provision.sh`).

Backends are the control-plane VMs on port 6443 (`lbPort`), health-checked
with `httpchk GET /healthz` over SSL. The published address is preferred
from the `vzNAT` lease when present, otherwise any network lease
(`lbAddress`); it lands on `LimaCluster.status.loadBalancerAddress`.

## Guest DNS

The control plane endpoint published on the `LimaCluster` is the load
balancer's guest DNS name plus port 6443 (`lbHostname`,
`publishControlPlaneEndpoint`):

```
host: lima-<namespace>-<cluster>-lb.local
port: 6443
```

Three pieces make that name work inside the guests:

1. Lima's `user-v2` network resolves `<hostname>.internal` between VMs
   (Lima's `pkg/networks/usernet` maps each instance hostname to its
   lease address).
2. The agent aliases the `.local` name to the `.internal` one: every
   instance template gets a `hostResolver.hosts` entry
   `lima-<instance>.local -> lima-<instance>.internal`
   (`createInstance`, `cmd/limactl-agent/main.go`).
3. `cloud/limactl/scripts/dns-provision.sh` is embedded as
   `DNSProvision()` (`cloud/limactl/dns.go`) and appended to every
   instance's provisioning; it points `resolvectl` at the interface DNS
   for `~local`:
   - `.local` lookups go through the instance DNS
   - mDNS multicast is not used; it does not cross VMs.

This matters for kubeadm: CAPI passes the cluster's
`spec.controlPlaneEndpoint` to kubeadm, whose certificates cover that
endpoint's hostname. Because the endpoint is the load balancer's own
guest DNS name, kubelets resolve and validate it against the SANs.

## Reaching the cluster from the host

The published endpoint is the load balancer's mDNS name, and the
workload kubeconfig uses it as its server address, so clients on the
host resolve `lima-<namespace>-<cluster>-lb.local` as well. That
resolution goes through the host's mDNS resolver, not the guest-side
pieces above:

1. The guest advertises its hostname over mDNS; Lima turns on
   `systemd-resolved`'s mDNS inside every guest for this.
2. The host resolver answers `*.local`:
   - macOS: `mDNSResponder` is built in; nothing to do.
   - Linux: no mDNS daemon by default; install one (see below).

```mermaid
flowchart LR
    HOST["host client<br/>kubectl"] -->|"lima-ns-cluster-lb.local"| RES["mDNS resolver<br/>mDNSResponder (macOS)<br/>Avahi / systemd-resolved (Linux)"]
    RES --> LB["LB VM<br/>HAProxy"]
    LB -->|":6443"| CP["control-plane VMs"]
```

The host sees the advertisement on the `vzNAT` and `shared` networks;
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

The `LimaCluster` reconciler (`ensureLBDNS`,
`controllers/limacluster_controller.go`) keeps three objects in sync so
the endpoint resolves inside the cluster without mDNS. All are applied
with server-side apply under the field owner
`cluster-api-provider-lima` (`lbFieldOwner`).

```mermaid
flowchart TB
    POD["pod client<br/>kubelet, kubeadm"] -->|"lima-ns-cluster-lb.local:6443"| DNS["CoreDNS<br/>rewrite regex"]
    DNS --> SVC["headless Service<br/>cali-system"]
    SVC --> SLICE["EndpointSlice<br/>one address: the LB lease"]
    SLICE --> LB["LB VM (HAProxy)<br/>leased address"]
    LB -->|":6443"| CP["control-plane VMs"]
    REC["LimaCluster reconciler<br/>ensureLBDNS"] -.server-side apply.-> SVC
    REC -.server-side apply.-> SLICE
    REC -.patches Corefile.-> DNS
```

The headless Service and its EndpointSlice are named after the load
balancer's hostname (`lima-<namespace>-<cluster>-lb`) in `cali-system`
(`lbDNSNamespace`). Example for the `quick-start` cluster in namespace
`default` with a `vzNAT` lease of `192.168.104.2`:

```yaml
apiVersion: v1
kind: Service
metadata:
  name: lima-default-quick-start-lb
  namespace: cali-system
  labels:
    cluster.x-k8s.io/cluster-name: quick-start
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
    cluster.x-k8s.io/cluster-name: quick-start
    kubernetes.io/service-name: lima-default-quick-start-lb
addressType: IPv4
ports:
  - port: 6443
    protocol: TCP
endpoints:
  - addresses:
      - 192.168.104.2
```

`ensureCoreDNSRewrite` appends one `rewrite` plugin to the `.:53`
server block of the `kube-system/coredns` ConfigMap:

```
rewrite name regex ^lima-(.*)\.local\.?$ lima-{1}.cali-system.svc.cluster.local.
```

So `lima-default-quick-start-lb.local` rewrites to the Service, and
CoreDNS answers from the EndpointSlice — the LB VM's leased address.
The endpoint is the load balancer's own guest DNS name, so it matches
the kubeadm SANs (see [Guest DNS](#guest-dns)). Service and EndpointSlice
are removed with the cluster (`deleteLBDNS`); the rewrite rule goes
with the Corefile it was patched into.