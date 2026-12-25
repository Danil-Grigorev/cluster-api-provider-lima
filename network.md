# Design: cross-VM networking via Lima `user-v2`

## Question

The example cluster declares `clusterNetwork` pod/service CIDRs and runs
kubeadm nodes on Lima VMs. Do the VMs have cross-VM communication today,
and what would it take to make `clusterNetwork` real? Is `user-v2`
networking the right lever, and how many Lima networks does a cluster need?

## Short answers

- **No, there is no cross-VM communication today.** Each VM gets Lima's
  default user-mode network: VMs are isolated from each other. The only
  channels are host↔guest (SSH/port forwarding) and guest↔internet (NAT).
  This is why the control-plane endpoint is a placeholder and the e2e
  parks the worker machine at `WaitingForControlPlaneInitialized`.
- **One Lima network is enough, not two.** The pod and service CIDRs are
  cluster-internal: the service CIDR is purely virtual (kube-proxy), the
  pod CIDR rides a CNI overlay (flannel vxlan) *on top of* the node
  network. A single shared node network carries everything.
- **`user-v2` is the right mechanism and the simplest one**: no root, no
  host configuration (the network exists by default), VM↔VM connectivity
  plus guest-side DNS.
- **The CIDR values themselves need no provider change**: CAPI already
  consumes `Cluster.spec.clusterNetwork` and renders it into the kubeadm
  configuration.

## What `clusterNetwork` requires, and who does it

CAPI's bootstrap provider already consumes the Cluster CIDRs
(`cluster-api@v1.15.0-rc.1`,
`bootstrap/kubeadm/reconcilers/kubeadmconfig/kubeadmconfig_controller.go:1418-1426`):

```go
// Use ClusterNetwork settings, if defined
if cluster.Spec.ClusterNetwork.ServiceDomain != "" {
    data.DNSDomain = new(cluster.Spec.ClusterNetwork.ServiceDomain)
}
if len(cluster.Spec.ClusterNetwork.Services.CIDRBlocks) > 0 {
    data.ServiceSubnet = new(cluster.Spec.ClusterNetwork.Services.String())
}
if len(cluster.Spec.ClusterNetwork.Pods.CIDRBlocks) > 0 {
    data.PodSubnet = new(cluster.Spec.ClusterNetwork.Pods.String())
}
```

So `pods.cidrBlocks` / `services.cidrBlocks` flow into the rendered
kubeadm init/join configuration (kube-apiserver `--service-cluster-ip-range`,
controller-manager cluster CIDR, node podCIDR allocation) with **no provider
involvement**. What is missing is everything those values presuppose:

| Piece | Requirement | Owner |
| --- | --- | --- |
| Service CIDR `10.128.0.0/12` | nothing — virtual IPs programmed by kube-proxy | works as soon as the cluster forms |
| Pod CIDR `192.168.0.0/16` | a CNI that allocates from it and connects pods across nodes | user-applied CNI add-on (e.g. flannel with `--pod-network-cidr=192.168.0.0/16`); consistent with the node template's "CNI is a cluster-scope add-on" note |
| Pod-to-pod across nodes | node-level connectivity for the overlay (flannel vxlan: UDP/8472 between node IPs) | **the gap this design closes** |
| Node↔API-server and node↔node reachability | all nodes on one routable network | **the gap this design closes** |

Two Lima networks would only be needed to route pod traffic *natively*
(no encapsulation, pod IPs real on the node network). That requires a
routing CNI and per-node routes on the host side; it is strictly more
moving parts than an overlay for the same outcome. Rejected.

## Findings: Lima `user-v2` (verified against `~/Documents/fun/lima`, v2.3.0)

- **Definition.** Networks are named entries in
  `<LIMA_HOME>/_config/networks.yaml` (`pkg/networks/networks.TEMPLATE.yaml`).
  Since v0.18 a `user-v2` network (mode `user-v2`, gateway `192.168.104.1`,
  `/24`) is injected into any config that does not define one
  (`pkg/networks/config.go:110`). No host-side setup is required.
- **No root.** `user-v2` is the only non-bridged mode that needs no sudo
  (`pkg/networks/sudoers.go`: user-v2 entries are skipped when building the
  sudoers file). It is implemented by `pkg/networks/usernet` on top of
  gvisor-tap-vsock: one user-mode daemon per network, sockets under
  `<LIMA_HOME>/_networks/<name>/`.
- **Instance reference.** A template opts in with
  `networks: [{lima: user-v2}]` (`limatype.Network.Lima` = network name).
  Validation (`pkg/limayaml/validate.go:621`+) rejects references to
  networks not defined in `networks.yaml`; `user-v2` is accepted on both
  darwin and linux (non-usernet user networks on Linux would be warned
  experimental — user-v2 is not).
- **VM↔VM communication.** All instances referencing the same network sit
  on the same subnet and reach each other directly. Enabling it disables
  the default user-mode network for that instance (so the guest ends up
  with a single NIC — see Caveats).
- **Guest-side DNS.** Each instance is resolvable from the others as
  `lima-<instance-name>.internal` (dots/underscores dashed —
  `pkg/instance/hostname/hostname.go`). The name→IP zones are registered
  with the network daemon when an instance starts
  (`pkg/networks/usernet/client.go`, `ConfigureDriver` → `AddDNSHosts`),
  and IPs come from the daemon's DHCP leases (MAC → IP).
- **Host-side discovery.** `pkg/networks/usernet.Client` exposes
  `Leases()` and `ResolveIPAddress()` over the network's endpoint socket —
  importable if the provider ever needs node IPs on the host.
- **Transport.** Works with qemu and vz; NAT to the internet is preserved;
  SSH keeps working through usernet port forwarding
  (`ResolveAndForwardSSH`).

## Design

1. **Mirror `networks` in the CRD.** Add to `LimaTemplate`
   (`api/v1alpha1/limavmtemplate_types.go`):

   ```go
   // Networks lists the Lima networks the instance attaches to.
   // +optional
   // +kubebuilder:validation:MinItems=1
   Networks []LimaNetwork `json:"networks,omitempty"`
   ```

   with `LimaNetwork` mirroring the subset of `limatype.Network` the
   provider needs (`lima`, `macAddress`, `interface`, `metric`), and the
   conversion in `marshalLimaTemplate` (`controllers/limamachine_controller.go`)
   copying them onto `limatype.LimaYAML.Networks`. No new dependency: the
   provider already imports `limatype`/`limayaml`, and the wire format is
   unchanged (template bytes travel via `StartRequest.TemplateYAML`).

2. **Example templates attach the default network.** The node VM templates
   in `examples/` add:

   ```yaml
   spec:
     template:
       networks:
       - lima: user-v2
   ```

   Nothing else: the network exists by default, needs no root, and needs
   no host configuration.

3. **CNI stays a user-applied add-on.** The provider guarantees node
   networking only. To make `clusterNetwork` effective, the user applies a
   CNI whose pod CIDR matches the Cluster's
   (`--pod-network-cidr=192.168.0.0/16` for the example); flannel vxlan
   then rides the `user-v2` subnet. The node template keeps its "CNI is a
   cluster-scope add-on" stance.

4. **kubeadm node addressing.** With `user-v2` replacing the default
   network the guest has a single NIC, so kubeadm's default-interface
   node-IP discovery has no ambiguity to get wrong (verify during e2e;
   no provider code assumed).

## Remaining gaps (out of scope, ordered by closeness)

- **Control-plane endpoint exposure.** `user-v2` DNS resolves
  `lima-<instance>.internal`, but `controlPlaneEndpoint.host` is an
  arbitrary user-chosen string (`quick-start-control-plane`), and the
  instance name carries a random machine suffix. Options, cheapest first:
  1. keep the endpoint host and have the provider write an `/etc/hosts`
     entry in each guest before bootstrap runs (the host side can resolve
     the CP instance IP via the usernet leases API);
  2. deterministic instance naming so a fixed `lima-….internal` name is
     predictable at Cluster-apply time;
  3. port-forwarded endpoint (host local port → guest 6443) — note that
     under user-mode networking the host cannot dial guest IPs directly,
     only through the usernet API/forwarding, so management-cluster
     reachability needs its own mechanism regardless.
  This is the same "workload API endpoint not exposed yet" frontier the
  e2e already documents.
- **Subnet overlap.** The default `user-v2` subnet `192.168.104.0/24`
  does not overlap the example CIDRs (pods `192.168.0.0/16`, services
  `10.128.0.0/12`). If a cluster's pod CIDR ever collides with a Lima
  network subnet, define a named network in `networks.yaml` with a
  non-colliding gateway; the CRD reference already supports any network
  name.

## Alternatives considered

- **`shared` / `bridged` / `host` networks** — give real L2 connectivity
  but require the privileged helper (`socket_vmnet` / `lima-privileged-net`)
  and sudoers setup on the host. Heavy for a user-mode provider; rejected.
- **Two Lima networks (one per CIDR)** — see above; the pod/service CIDRs
  do not need host-level networks at all. Rejected.
- **Port forwarding only** (default network + forwards) — gives
  host→guest access to specific ports but no VM↔VM routing, so no overlay
  and no node-to-node traffic. Rejected.

## Caveats

- **`user-v2` disables the default user-mode network** for the instance.
  Anything relying on the default network's behavior (e.g. `host.lima.internal`
  quirks, DHCP-based SSH forwarding specifics) changes; the agent's SSH path
  goes through usernet forwarding instead.
- **DNS zones are registered at instance start** and live in the network
  daemon; a stopped instance's name may not resolve. Ordering (CP up before
  workers join) already matches CAPI's provisioning order.
- **MTU**: overlay traffic is encapsulated; the usernet MTU should be
  checked against flannel vxlan overhead during e2e.
- **Mirror drift**: `LimaNetwork` mirrors a subset of `limatype.Network`;
  grow it on demand, as with the rest of `LimaTemplate`.

## Changes summary

| File | Change |
| --- | --- |
| `api/v1alpha1/limavmtemplate_types.go` | add `Networks []LimaNetwork` to `LimaTemplate`; add `LimaNetwork` mirror type |
| `controllers/limamachine_controller.go` | copy `Networks` onto `limatype.LimaYAML` in `marshalLimaTemplate` |
| `examples/*.yaml` | node templates attach `networks: [{lima: user-v2}]`; regenerate CRDs (`make manifests generate`) |