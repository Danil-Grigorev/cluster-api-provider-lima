# Architecture

[[_TOC_]]

## Overview

`cluster-api-provider-lima` (CALI) is a Cluster API infrastructure provider that provisions [Lima](https://lima-vm.io) virtual machines.

**Lima has no daemon or API of its own.** `limactl` is a CLI managing per-user instances through host agents and files under `~/.lima`. CALI fills the daemon gap with `limactl-agent`, a host-side service exposing the operations the provider needs. The controller never talks to Lima directly.

```mermaid
flowchart TB
    subgraph HOST["host"]
        AGENT["limactl-agent"]
        LIMACTL["limactl"]
        VM["VM qemu/vz"]
        AGENT --> LIMACTL --> VM
    end
    subgraph MGR["controller manager"]
        REC["reconcilers"]
        ADAPTER["adapter"]
        REC --> ADAPTER
    end
    ADAPTER -- socket --> AGENT
```

The single integration point is a Unix socket at the fixed path `/tmp/lima-agent/agent.sock`; both sides agree on it, nothing is configurable. In a dev kind cluster the socket is bind-mounted into the node under the same path.

## Components

| Component | Location | Role |
|---|---|---|
| CRDs | `api/v1alpha1` | `LimaCluster`, `LimaMachine`, `LimaMachineTemplate`, `LimaVMTemplate` |
| Provider contract | `cloud/limactl` | `Client` interface, wire types; instances are upstream `limatype.Instance` |
| Adapter | `cloud/limactl/adapter` | The only `Client` implementation |
| limactl-agent | `cmd/limactl-agent` | Host daemon: reads instances via Lima's `pkg/store`; runs `limactl` for start/delete |
| Reconcilers | `controllers` | Provision/delete Lima instances for `LimaMachine` and `LimaCluster` objects |
| Manifests | `config`, `deploy` | kustomize CRDs/RBAC/manager, kind setup |

## The contract

`cloud/limactl.Client` is the seam everything is built around:

```go
type Client interface {
    GetStatus(ctx, name) (*InstanceStatus, error)
    Start(ctx, name, req StartRequest) error
    Prepare(ctx, name, req StartRequest) error
    Delete(ctx, name) error
    WriteLBConfig(ctx, name, config string) error
    HostDefaults(ctx) (*HostDefaults, error)
}
```

- The reconcilers depend only on this interface; they never invoke `limactl`. The adapter is the sole production implementation; tests use fakes.
- Instance data is upstream's `limatype.Instance`, what `limactl list --json` marshals.
  - The agent reads instances in-process via Lima's `pkg/store`.
  - Broken instances report their errors in `Instance.Errors`.
- Agent and adapter share the wire types (`StartRequest`, `InstanceStatus`) from `cloud/limactl`.
- `Prepare` creates an instance from the template, fills the host download cache, then deletes it without booting (`limavmtemplate_controller`).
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
3. The adapter `POST /v1/instances/{name}/start`; the agent launches `limactl start ...` asynchronously and returns `202` plus an `Operation`.
   1. One operation per instance.
   2. Conflicts get `409` → `ErrBusy`.
   3. Delete preempts.
4. The reconciler requeues and polls `GetStatus` until `Running` or the operation fails.
5. The reconciler sets `status.providerID` to `lima://<instance-name>`; a finalizer guards deletion.

## Install and autostart

`limactl-agent install` registers the daemon with the host service manager: launchd on macOS, a systemd user unit on Linux (`RunAtLoad`, restart on failure). At install time it locates `limactl` and the qemu system emulator best-effort and warns when either is missing. The qemu directory is prepended to the unit's `PATH` because service managers don't inherit the user's shell PATH. With no qemu installed, use `vmType: vz` instead.

`vmType` flows into the instance via `StartRequest.TemplateYAML`, rendered by Lima's own marshaller in `marshalLimaTemplate`.

## Deployment topologies

All topologies use the same manager and adapter; only how the pod reaches `/tmp/lima-agent` differs.

### kind cluster (macOS primary dev setup)

`deploy/kind-config.yaml` bind-mounts the socket into the node at the same path, and the manager pod mounts it from the node; host, node and pod all agree on one socket location.

```mermaid
flowchart LR
    POD["manager pod"] --> M["hostPath /tmp/lima-agent"] --> AGENT["limactl-agent"] --> L["limactl"] --> VM["VM"]
```

`make deploy` automates the loop: kind cluster → build/load image → start agent → apply manager. The agent runs as the normal user (Lima refuses root). On the host the manager uses the identical socket path; `make run` starts the agent if needed.

## Security model

- No authentication, like the Docker daemon socket: being able to connect is the only requirement. The socket file mode makes filesystem permissions the access control.
- Instance names are derived by `SanitizeInstanceName`, never taken raw from user input; the agent rejects names containing path separators.

## Naming

Names derive deterministically from the owning object: `<namespace>-<name>`, lowercased, sanitized, truncated to 63 chars with a hash suffix when longer (`cloud/limactl.SanitizeInstanceName`). Provider IDs follow `lima://<instance-name>`.

## Cluster endpoint: LB VM and DNS

Each CAPI cluster gets a dedicated HAProxy VM named `<cluster>-lb`, created and deleted with the `LimaCluster`. The controller renders the config from a Go template (backends: control-plane VM IPs on `:6443`), writes it via `WriteLBConfig`, and the mount lands in the guest's haproxy config path. The chosen address is published as `status.loadBalancerAddress`.

DNS is maintained by the controller rather than proxied: a headless Service and an EndpointSlice carrying the LB VM address in `cali-system`, plus a CoreDNS rewrite rule mapping the stable guest hostname `lima-<suffix>.local` onto `<svc>.cali-system.svc.cluster.local`. The endpoint matches the kubeadm SANs, and these objects are removed with the cluster.

```mermaid
flowchart LR
    subgraph host["host"]
        subgraph LB["<cluster>-lb"]
            HAP["haproxy"]
        end
        subgraph CP["control planes"]
            API0[":6443"]
        end
        HAP -- backend --> API0
    end
    CLIENT["kubectl"] --> DNS["CoreDNS rewrite<br/>lima-X.local → cali-system svc"]
    DNS --> SLICE["EndpointSlice = LB VM address"] --> HAP
```

## Async semantics

Agent operations are asynchronous: VM lifecycle takes minutes. The agent tracks the last operation per instance in memory; nothing is persisted; after a restart clients re-derive state from Lima's store. `ErrBusy` (requeue) replaces blocking. History lives in the controller's reconcile loop, which polls `GetStatus`.