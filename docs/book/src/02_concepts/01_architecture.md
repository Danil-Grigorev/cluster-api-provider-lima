# Architecture

## Overview

`cluster-api-provider-lima` (CALI) is a Cluster API infrastructure provider that provisions [Lima](https://lima-vm.io) virtual machines.

**Lima has no daemon or API of its own.** `limactl` is a CLI managing per-user instances through host agents and files under `~/.lima`. CALI fills the daemon gap with `limactl-agent`, a host-side service exposing the operations the provider needs. The controller never talks to Lima directly.

```mermaid
C4Container
title CALI containers

Container(mgr, "Cluster API manager", "Go", "reconcilers + adapter")
Container(agent, "limactl-agent", "Go daemon", "host-side Lima ops")
Container(vm, "Lima VM", "qemu/vz", "instance")

Rel(mgr, agent, "calls", "Unix socket")
Rel(agent, vm, "runs", "limactl")
```

Inside the manager, reconcilers drive the adapter, which is the only component that reaches the agent socket.

The single integration point is a Unix socket at the fixed path `/tmp/lima-agent/agent.sock`. Both sides agree on it. Nothing is configurable. In a dev kind cluster the socket is bind-mounted into the node under the same path.

## Components

| Component | Location | Role |
|---|---|---|
| CRDs | `api/v1alpha1` | `LimaCluster`, `LimaClusterTemplate`, `LimaMachine`, `LimaMachineTemplate`, `LimaVMTemplate` |
| Provider contract | `cloud/limactl` | `Client` interface, wire types. Instances are upstream `limatype.Instance` |
| Adapter | `cloud/limactl/adapter` | The only `Client` implementation |
| limactl-agent | `cmd/limactl-agent` | Host daemon: reads instances via Lima's `pkg/store`. It runs `limactl` for start/delete |
| Reconcilers | `controllers` | Provision/delete Lima instances for `LimaMachine` and `LimaCluster` objects |
| Manifests | `config`, `deploy` | kustomize CRDs/RBAC/manager, kind setup |

## The contract

`cloud/limactl.Client` (see `cloud/limactl/limactl.go`) is the seam everything is built around: `GetStatus`, `Start`, `Prepare`, `Delete`, `WriteLBConfig`, and `HostDefaults`.

- The reconcilers depend only on this interface. They never invoke `limactl`. The adapter is the sole production implementation. Tests use fakes.
- Instance data is upstream's `limatype.Instance`, what `limactl list --json` marshals.
  - The agent reads instances in-process via Lima's `pkg/store`.
  - Broken instances report their errors in `Instance.Errors`.
- Agent and adapter share the wire types (`StartRequest`, `InstanceStatus`) from `cloud/limactl`.
- `Prepare` creates an instance from the template, fills the host download cache, then deletes it without booting. See the [LimaVMTemplate controller](04_controllers.md#limavmtemplate).
- There is no local/exec implementation: two implementations drift in semantics, and the controller must not depend on how it was deployed.

## Request flow (machine provisioning)

```mermaid
sequenceDiagram
    participant REC as reconciler
    participant ADP as adapter
    participant AGENT as limactl-agent
    participant LIMA as limactl

    REC->>ADP: Start(name, StartRequest)
    ADP->>AGENT: POST /v1/instances/{name}/start
    AGENT-->>ADP: 202 + Operation
    Note over AGENT,LIMA: limactl start runs detached
    loop requeue until Running
        REC->>ADP: GetStatus(name)
        ADP->>AGENT: GET /v1/instances/{name}
        AGENT-->>ADP: InstanceStatus
        ADP-->>REC: status (409 conflict becomes ErrBusy)
    end
    REC->>REC: providerID, Ready=True
```

1. CAPI core creates a `LimaMachine` from a `LimaMachineTemplate`.
2. `LimaMachineReconciler` resolves the template (including `vmType`) into YAML and calls `Lima.Start(ctx, name, StartRequest{...})`.
3. The adapter `POST /v1/instances/{name}/start`. The agent launches `limactl start ...` asynchronously and returns `202` plus an `Operation`.
   1. One operation per instance.
   2. Conflicts get `409` → `ErrBusy`.
   3. Delete preempts.
4. The reconciler requeues and polls `GetStatus` until `Running` or the operation fails.
5. The reconciler sets `status.providerID` to `lima://<instance-name>`. A finalizer guards deletion.

## Install and autostart

`limactl-agent install` registers the daemon with the host service manager so it starts automatically. Host package requirements (qemu, privileged network helpers) are listed in [Prerequisites](../01_getting_started/01_prerequisites.md).

`vmType` flows into the instance via `StartRequest.TemplateYAML`, rendered by Lima's own marshaller in `marshalLimaTemplate`.

## Deployment topologies

All topologies use the same manager and adapter. They differ only in how the pod reaches `/tmp/lima-agent`.

### kind cluster (macOS primary dev setup)

`deploy/kind-config.yaml` bind-mounts the socket into the node at the same path, and the manager pod mounts it from the node. Host, node and pod all agree on one socket location.

```mermaid
flowchart LR
    POD["manager pod"] --> M["hostPath /tmp/lima-agent"] --> AGENT["limactl-agent"] --> L["limactl"] --> VM["VM"]
```

`make deploy` automates the loop: kind cluster → build/load image → start agent → apply manager. The agent runs as the normal user (Lima refuses root). On the host the manager uses the identical socket path. `make run` starts the agent if needed.

## Security model

- No authentication, like the Docker daemon socket: being able to connect is the only requirement. The socket file mode makes filesystem permissions the access control.
- Instance names are derived from the owning object, never taken raw from user input. The agent rejects names containing path separators.

## Naming

Names derive deterministically from the owning object: `<namespace>-<name>`, lowercased, sanitized, truncated to 63 chars with a hash suffix when longer (`cloud/limactl.SanitizeInstanceName`). Provider IDs follow `lima://<instance-name>`.

## Cluster endpoint: LB VM and DNS

Each CAPI cluster gets a dedicated HAProxy VM (`<namespace>-<cluster>-lb`) that fronts the control plane on `:6443`. The controller keeps in-cluster DNS resolution in sync with it. The full explanation lives in [Networking → The load balancer VM](02_networking.md#the-load-balancer-vm), with [Guest DNS](02_networking.md#guest-dns) and [in-cluster resolution](02_networking.md#in-cluster-resolution-service-endpointslice-coredns-rewrite).

## Async semantics

Agent operations are asynchronous: VM lifecycle takes minutes. The agent tracks the last operation per instance in memory. Nothing is persisted. After a restart clients re-derive state from Lima's store. `ErrBusy` (requeue) replaces blocking. History lives in the controller's reconcile loop, which polls `GetStatus`.

Related: [Prerequisites](../01_getting_started/01_prerequisites.md),
[Installation](../01_getting_started/02_installation.md),
[Networking](02_networking.md),
[Controllers](04_controllers.md),
[Developer guide](../03_developer/index.md).