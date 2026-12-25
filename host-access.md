# Design: LimaCluster LB VM with host-accessible frontend

> **Status: ready.** The design is approved; implementation is not
> started. The TODO checklists below are the implementation work list.

## Goal

The `LimaCluster` controller provisions one load-balancer VM per cluster,
named `<namespace>-<cluster>-lb`, that:

- **backends**: the cluster's control-plane VMs, `kube-apiserver :6443`,
  reached over the `user-v2` network (VM↔VM);
- **frontend**: a single IP:6443 that is a **real address reachable from
  the host network** (not port forwarding), so it can serve as the
  cluster's `controlPlaneEndpoint`;
- is created with the cluster and deleted with it.

VM roles and their networks — control-plane VMs (`host` role) ride the
`user-v2` VM↔VM channel; the LB's host reachability depends on the VM
type — Lima documents exactly two paths (verified against the Lima docs
and the local lima checkout, `~/Documents/fun/lima`):

| Role   | VM type  | Host platform | Network                  | Lima config                          |
|--------|----------|---------------|--------------------------|--------------------------------------|
| `host` | any      | any           | `user-v2`                | `networks: [{lima: user-v2}]`        |
| `lb`   | `vz`     | macOS >= 13   | `vzNAT`                  | `networks: [{vzNAT: true},{lima: user-v2}]`          |
| `lb`   | `qemu`   | macOS         | `shared` (socket_vmnet)  | `networks: [{lima: shared}]`         |
| `lb`   | `qemu`   | Linux         | `shared` (lima-privileged-net) | `networks: [{lima: shared}]`    |

Key facts from the docs (https://lima-vm.io/docs/config/network/…):

- **vzNAT** (`vznat.md`): Lima >= 0.14, macOS >= 13, VZ instances only.
  Assigns a real IP reachable from the host. Needs no `socket_vmnet`
  binary and no sudoers file; better throughput. The IP range is not
  specifiable.
- **Managed networks (macOS)** (`managed/macos.md`): `socket_vmnet`
  provides `shared` (192.168.105.0/24, gateway 192.168.105.1), `host`
  (192.168.106.0/24) and `bridged`. The binary must be installed as root
  into a secure path (`/opt/socket_vmnet`) and sudoers set up with
  `limactl sudoers`. Networks are declared in
  `$LIMA_HOME/_config/networks.yaml` (auto-created with the defaults
  above). Daemon starts/stops automatically with the first/last
  referencing instance. Instance reference: `networks: [{lima: shared}]`.
- **Managed networks (Linux)** (`managed/linux.md`): Lima >= 2.3,
  **experimental**, QEMU instances only. `lima-privileged-net` helper
  creates a bridge per network (`lima-shared` for `shared`) plus a tap
  per instance, DHCP/DNS via `dnsmasq` (must be installed). Same
  `networks.yaml` and same `networks: [{lima: shared}]` reference; same
  `limactl sudoers` setup, regenerated whenever `networks.yaml` or the
  helper changes. Firewall (firewalld/ufw/iptables) rules are managed
  automatically.
- `shared` guests are reachable **from the host but not from other
  machines on the LAN** — exactly what the LB frontend needs.

## Current state

- `controllers/limacluster_controller.go` — finalizer + Ready only;
  `LimaClusterSpec` is empty; no `limactl.Client` injected.
- `cmd/limactl-agent/main.go` — `createInstance` **overwrites** the
  template networks unconditionally:
  `exprs = append(exprs, fmt.Sprintf(".networks = [{\"lima\": %q}]", usernetName))`
  — every instance is forced onto `user-v2`.
- `InstanceStatus.NetworkIPs` resolves IPs only from `user-v2` DHCP
  leases (usernet client). vzNAT / socket_vmnet leases are not read.
- `architecture.md` already sketches the `<cluster>-lb` HAProxy VM and
  flags the two missing pieces: a limactl-agent capability for writing
  config into / reloading the VM, and host-exposure of the frontend.
  This document designs both.

## Design

The LB VM attaches to **two** Lima networks:

1. `user-v2` — to reach the control-plane backends (VM↔VM channel that
   already exists for every machine);
2. the host-access network — `vzNAT` (vz) or `lima: shared` (qemu) —
   which gives the frontend its host-reachable IP.

Both can coexist on one instance: the vz driver attaches a usernet
device and a vzNAT device side by side
(`pkg/driver/vz/vm_darwin.go` iterates `inst.Networks`).

### 1. CRD surface

- [ ] `spec.controlPlaneEndpoint` per the InfraCluster contract
      (https://cluster-api.sigs.k8s.io/developer/providers/contracts/infra-cluster.html):
      the controller surfaces the LB frontend host and port there, and
      the core Cluster controller bubbles it up to
      `Cluster.spec.controlPlaneEndpoint` (extend `LimaClusterSpec`):

```go
	// ControlPlaneEndpoint is the endpoint used to communicate with
	// the control plane; the controller sets it from the LB frontend.
	// +optional
	ControlPlaneEndpoint clusterv1.APIEndpoint `json:"controlPlaneEndpoint,omitempty"`
```

- [ ] `make manifests generate` to regenerate CRDs and deepcopy.

The LB VM type is not a CRD field: the controller renders the template
without `vmType` and resolves it with `driverutil.ResolveVMType`
(Lima's default: `vz` on darwin, `qemu` elsewhere, non-native arches
forced to `qemu`). The resolved type decides the host-access network —
`vzNAT` for vz, `shared` for qemu — and the controller always passes
the network to the agent explicitly in the start request (section 2);
the agent never defaults or guesses a network.

### 2. limactl-agent: explicit networks
Changes around network declaration — the agent must never guess or
default the network; every `Start` declares them explicitly:

- [ ] **Explicit networks at creation.**

  1. `StartRequest` gains the networks (`cloud/limactl/api.go`, next
     to `Provision`):

```go
	// Networks declares the Lima networks to attach the instance
	// to. Callers must always declare them; the agent applies them
	// verbatim and rejects a start with no networks.
	Networks []limatype.Network `json:"networks,omitempty"`
```

  2. The agent applies them verbatim and rejects an empty list
     (`cmd/limactl-agent/main.go`, replacing the forced
     `.networks = [{"lima": "user-v2"}]` append at anchor `T0T`,
     and dropping the `usernetName` constant):

```go
	if len(req.Networks) == 0 {
		return nil, errors.New("networks must be declared")
	}
	entries, err := json.Marshal(req.Networks)
	if err != nil {
		return nil, err
	}
	exprs = append(exprs, fmt.Sprintf(".networks = %s", entries))
```

  3. The `LimaMachine` controller always passes
     `Networks: []limatype.Network{{Lima: "user-v2"}}`; the
     `LimaCluster` controller passes the network matching the
     resolved VM type (`{VZNAT: ptr.To(true)}` for vz,
     `{Lima: "shared"}` for qemu; section 1).

- [ ] **Network prerequisites check.** `shared` fails at VM start
      without the host setup (socket_vmnet binary / sudoers on macOS,
      `lima-privileged-net` + dnsmasq on Linux). Minimal response:
      let the start operation fail with limactl's error surfaced
      through `Operation.Error`; no pre-flight check in v1.

### 3. LimaCluster controller

- [ ] Inject `LimaClient` into `LimaClusterReconciler`
      (anchors `xY0`–`HeL` in `controllers/limacluster_controller.go`,
      mirroring `LimaMachineReconciler`), and wire it in `main.go`
      (the `LimaClusterReconciler{...}` construction at line 91).

- [ ] Reconcile (non-delete) flow, replacing the
      "No provisioning logic yet" block (anchors `g3R`–`K1n`):

```go
	// 1. List the cluster's LimaMachines and take their InternalIPs.
	//    The LimaMachine controller's provisioning logic keeps them in
	//    sync — additions and removals are reflected there. This is the
	//    only source of truth for the backends: a set InternalIP is
	//    assumed to exist and point correctly.
	// 2. Render haproxy.cfg from the backend list into the LB's
	//    host-side mount directory (so the config exists before boot).
	// 3. Ensure the LB instance <ns>-<cluster>-lb is running.
	// 4. Set spec.controlPlaneEndpoint on the LimaCluster: port defaults
	//    to 6443; host is set to <frontend-ip> only when empty (user
	//    override respected) — the CAPD pattern. The Cluster controller
	//    bubbles it up to Cluster.spec.controlPlaneEndpoint
	//    (frontend IP source TBD — see Open questions).
	// 5. Ready condition.
```

- [ ] **Backend discovery**: list `LimaMachine`s with the cluster
      label `cluster.x-k8s.io/cluster-name` in the cluster namespace
      and take their `InternalIP`s. The LimaMachine controller keeps
      them in sync and a set `InternalIP` is assumed to exist and
      point correctly — no label-based control-plane selection or
      field index needed.

- [ ] **LB instance**: started through the same
      `limactl.Client.Start` path, name
      `limactl.SanitizeInstanceName(namespace, name+"-lb")`, with an
      embedded template (Go string constant in the controller
      package):

```go
// lbTemplate is the built-in LB VM template. It declares no
// networks; the host-access network rides the start request. The
// <instance> placeholder is rendered with the LB instance name; the
// mount exposes a tmp config directory to the guest, so host
// restarts clean it up without controller-managed deletion.
const lbTemplate = `
base:
- template:_images/ubuntu-lts
mounts:
- location: "/tmp/capl/<instance>"
  mountPoint: /etc/haproxy
provision:
- mode: system
  script: |
    #!/bin/bash
    set -eux -o pipefail
    apt-get update && apt-get install -y haproxy
    systemctl enable haproxy
`
```

      The template declares neither networks nor a vmType (the controller
      resolves the VM type via `driverutil.ResolveVMType`, section 1).
      The start request declares the network: `{VZNAT: ptr.To(true)}` for
      vz, `{Lima: "shared"}` for qemu. The controller converts the template with the same
      `marshalLimaTemplate` path used for machines (move it to a
      shared helper if the duplication grows), so the LB template is a
      real Lima template byte-for-byte. The mount gives the guest
      access to the directory where the controller writes haproxy.cfg.

- [ ] **HAProxy config via mounted directory**: the LB template
      mounts a tmp host directory (`/tmp/capl/<instance>`) onto the
      guest's `/etc/haproxy`; the controller renders haproxy.cfg from
      the backend list into that directory on the host. Being tmp,
      host restarts clean it up — no controller-managed cleanup.
      No guest exec, no config push. The provision script enables a
      systemd path unit that reloads HAProxy when the config file
      changes (details TBD; the config example will be added later).
      Re-render only when the backend set changes
      (compare against the last rendered config kept in memory or in
      an annotation on the LimaCluster).

- [ ] **Endpoint publication**: set `spec.controlPlaneEndpoint` on the
      LimaCluster itself once the LB is up — port defaults to 6443,
      host is set to the frontend IP only when empty (user override
      respected), following CAPD (`test/infrastructure/docker/
      reconcilers/backends/docker/dockercluster_backend.go`). Per the
      InfraCluster contract, the core Cluster controller bubbles this
      up to `Cluster.spec.controlPlaneEndpoint`, which unblocks the KCP
      controller, which refuses to create CP machines without a valid
      endpoint (see the placeholder comment in
      `examples/cluster.yaml`).

- [ ] **Deletion**: `reconcileDelete` deletes the LB instance via
      `LimaClient.Delete` (requeue while busy / while it exists), then
      drops the finalizer — same shape as
      `LimaMachineReconciler.reconcileDelete`.

- [ ] **Watches**: `For(&LimaCluster{})` plus a watch on
      `LimaMachine`s mapped to their cluster, so backend membership
      changes re-render the config. Requeue-with-delay while any step
      is pending (reuse `busyRetryDelay`).

### 4. TODO summary

- [ ] `api/v1alpha1/limacluster_types.go`: `spec.controlPlaneEndpoint` (clusterv1.APIEndpoint, InfraCluster contract); `make manifests generate`
- [ ] `cloud/limactl/api.go`: `StartRequest.Networks`
- [ ] `controllers/limamachine_controller.go`: pass `user-v2` in every start request
- [ ] `cmd/limactl-agent/main.go`: apply `StartRequest.Networks` verbatim, reject empty
- [ ] `controllers/limacluster_controller.go`: `LimaClient` injection; provision/reconcile/delete flow; LB template with config mount; resolve the LB VM type via `driverutil.ResolveVMType`; declare the LB network in the start request; write haproxy.cfg into the host-side mount dir; endpoint publication; machine watch
- [ ] `main.go`: wire `LimaClient` into `LimaClusterReconciler`
- [ ] `examples/cluster.yaml`: drop the `controlPlaneEndpoint` block from the Cluster — once implemented, the LimaCluster controller surfaces the endpoint per the InfraCluster contract and the CAPI core Cluster controller bubbles it up; it must not be set by the user anymore

## Open questions

- **Frontend IP provenance**: with no exec endpoint there is no
  mechanism to learn the LB frontend IP; the agent's
  `resolveNetworkIPs` reads usernet (Lima-managed) leases only, and
  the vzNAT range is not specifiable. TBD: how the controller learns
  the frontend IP — e.g. extending the agent's status resolution if
  Lima exposes host-access network leases host-side.
- **Linux host support**: the `shared` path on Linux is marked
  experimental in Lima docs. v1 targets macOS (vz default, qemu via
  socket_vmnet); the Linux path needs no extra controller code because
  the YAML reference is identical, but e2e coverage is out of scope.
- **LB image**: built-in ubuntu-lts + apt haproxy for v1; the
  `kindest/haproxy` container image used by CAPD does not apply to VMs.

## Changes summary

| File | Change |
| --- | --- |
| `api/v1alpha1/limacluster_types.go` | `spec.controlPlaneEndpoint` (clusterv1.APIEndpoint, InfraCluster contract) |
| `cloud/limactl/api.go` | `StartRequest.Networks` |
| `controllers/limamachine_controller.go` | pass `user-v2` in every start request |
| `cmd/limactl-agent/main.go` | apply `StartRequest.Networks` verbatim (reject empty) |
| `controllers/limacluster_controller.go` | LB provision/config/delete flow, machine watch |
| `main.go` | wire `LimaClient` into the cluster reconciler |
| `examples/cluster.yaml` | drop the `controlPlaneEndpoint` block — surfaced by CAPI core via the InfraCluster contract |