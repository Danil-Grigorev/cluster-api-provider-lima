# Architecture

## Overview

`cluster-api-provider-lima` (CALI) is a Cluster API infrastructure
provider that provisions [Lima](https://lima-vm.io) virtual machines.

**Lima has no daemon or API of its own.** `limactl` is a CLI managing
per-user instances through host agents and files under `~/.lima`. CALI
fills the daemon gap with `limactl-agent`, a small host-side service
exposing exactly the operations the provider needs. The controller never
talks to Lima directly.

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

The single integration point is `LIMA_AGENT_ENDPOINT`
(`http://host.docker.internal:9785` on macOS/Docker Desktop,
`http://172.18.0.1:9785` as the kind gateway on Linux).

## Components

| Component | Location | Role |
|---|---|---|
| CRDs | `api/v1alpha1` | `LimaCluster`, `LimaMachine`, `LimaMachineTemplate`, `LimaVMTemplate` |
| Provider contract | `cloud/limactl` | `Client` interface, wire types; instances are upstream `limatype.Instance` |
| Adapter | `cloud/limactl/adapter` | The only `Client` implementation |
| limactl-agent | `cmd/limactl-agent` | Host daemon: reads instances via Lima's `pkg/store`; runs `limactl` for start/delete |
| Reconcilers | `controllers` | Provision/delete Lima instances for `LimaMachine` objects |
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

- The reconcilers depend only on this interface; they never invoke
  `limactl`. The adapter is the sole production implementation; tests use
  fakes.
- Instance data is upstream's `limatype.Instance` — what
  `limactl list --json` marshals. The agent reads instances in-process via
  Lima's `pkg/store`; broken instances report their errors in
  `Instance.Errors`.
- Agent and adapter share the wire types (`StartRequest`,
  `InstanceStatus`) from `cloud/limactl`.
- `Prepare` creates an instance from the template, fills the host download
  cache, then deletes it without booting (`limavmtemplate_controller`).
- There is deliberately no local/exec implementation: two implementations
  drift in semantics, and the controller must not depend on how it was
  deployed.

## Request flow (machine provisioning)

1. CAPI core creates a `LimaMachine` from a `LimaMachineTemplate`.
2. `LimaMachineReconciler` resolves the template (including `vmType`) into
   YAML and calls `Lima.Start(ctx, name, StartRequest{...})`.
3. The adapter `POST /v1/instances/{name}/start`; the agent launches
   `limactl start ...` asynchronously and returns `202` plus an
   `Operation`. One operation per instance; conflicts get `409` →
   `ErrBusy`; delete preempts.
4. The reconciler requeues and polls `GetStatus` until `Running` or the
   operation fails (`opTimeout` default 15m guards `limactl` itself).
5. The reconciler sets `status.providerID` to `lima://<instance-name>`; a
   finalizer guards deletion.

## Install and autostart

`limactl-agent install` registers the daemon with the host service manager:
launchd on macOS, a systemd user unit on Linux (`RunAtLoad`, restart on
failure). It performs best-effort lookups at install time:

- `limactl` via `LookPath`; if missing, a warning says `--limactl` must be
  passed manually.
- The qemu system emulator (`qemu-system-x86_64`/`aarch64`) likewise; if
  found, its directory is **prepended to the unit's `PATH`**, because
  service managers don't inherit the user's shell PATH. If missing, a
  warning notes qemu VMs will fail to start — use `vmType: vz` in the
  `LimaVMTemplate` instead (or install qemu, e.g. `brew install qemu`).

`vmType` is validated (`qemu`/`vz` enum in `LimaVMTemplate`) and flows into
the instance via `StartRequest.TemplateYAML`, rendered by Lima's own
marshaller in `controllers.marshalLimaTemplate`.

## Deployment topologies

All topologies use the same manager and adapter; only the endpoint
differs.

### kind cluster (macOS primary dev setup): the manager pod
reaches the agent at `host.docker.internal:9785`. On Linux kind pods can't
reach host loopback, so the agent listens where the kind network can
see it and the manager uses the gateway IP (`172.18.0.1`) instead.

```mermaid
flowchart LR
    POD["manager pod"] -- HTTP --> EP["endpoint"] --> AGENT["limactl-agent"] --> L["limactl"] --> VM["VM"]
```

`make deploy` automates the whole loop: kind cluster → build/load image →
start agent → apply manager. The agent runs as the normal user (Lima
refuses root).

```sh
kind create cluster --name=cluster-api-provider-lima --config=deploy/kind-config.yaml
bin/limactl-agent --listen 0.0.0.0:9785
```

Caveats: `172.18.0.1` is usual but not guaranteed (check `docker network
inspect kind`). `0.0.0.0` exposes the unauthenticated agent to
the LAN; binding `172.18.0.1:9785` limits exposure but requires the kind
cluster to exist first. A host firewall may need to allow 9785 from the
Docker network.

Manager on the host: identical, over loopback (`127.0.0.1:9785`). `make run`
starts the agent if needed.

## Security model

- No authentication, like the Docker daemon socket: being able to connect
  is the only requirement. Binds `0.0.0.0` by default — pass `--listen` to
  restrict it on untrusted networks.
- Instance names are validated (`^[a-z0-9][a-z0-9-]{0,62}$`).

## Naming

Names derive deterministically from the owning object: `<namespace>-<name>`,
lowercased, sanitized, truncated to 63 chars with a hash suffix when longer
(`cloud/limactl.SanitizeInstanceName`). Provider IDs follow
`lima://<instance-name>`.

## Cluster endpoint: HAProxy LB VM

Each CAPI cluster gets a dedicated HAProxy VM named `<cluster>-lb`,
created/deleted with the `LimaCluster` (not a CAPI node; the `LB` flavor
installs HAProxy in the guest). The controller renders the config from a Go
template — backends are control-plane VM IPs on `:6443` — and writes
it via `PUT /v1/instances/{name}/lb-config` into `/tmp/capl/<instance>`,
mounted into the guest at `/etc/capl`. A guest systemd timer reloads
HAProxy on config-checksum changes.

The endpoint is a guest DNS name, `lima-<cluster>-lb.internal:6443`, so it
matches the kubeadm SANs. Lima's `user-v2` network resolves
`<hostname>.internal` VM-to-VM. Host-side clients don't resolve it: the
workload kubeconfig's `proxy-url` points at limactl-agent, whose CONNECT
proxy looks up the instance in Lima's store and tunnels to the leased
address.

```mermaid
flowchart LR
    subgraph host["host"]
        AGENT["limactl-agent"]
        subgraph LB["<cluster>-lb"]
            HAP["haproxy"]
        end
        subgraph CP["control planes"]
            API0[":6443"]
        end
        HAP -- backend --> API0
    end
    CLIENT["kubectl"] -- proxy-url --> AGENT
    AGENT -- CONNECT --> HAP
```

## Async semantics

Agent operations are asynchronous: VM lifecycle takes minutes. The agent
tracks the last operation per instance in memory; nothing is persisted —
after a restart clients re-derive state from Lima's store. `ErrBusy`
(requeue) replaces blocking. History lives in the controller's reconcile
loop, which polls `GetStatus`.