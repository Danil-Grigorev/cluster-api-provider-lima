# Architecture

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

The single integration point is a Unix socket at the fixed path `/tmp/lima-agent/agent.sock`. The same path holds inside a dev kind node.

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

`cloud/limactl.Client` (see `cloud/limactl/limactl.go`) is the seam everything is built around:

```go
type Client interface {
	GetStatus(ctx context.Context, name string) (*InstanceStatus, error)
	Start(ctx context.Context, name string, req StartRequest) error
	Prepare(ctx context.Context, name string, req StartRequest) error
	Delete(ctx context.Context, name string) error
	WriteLBConfig(ctx context.Context, name, config string) error
	HostDefaults(ctx context.Context) (*HostDefaults, error)
}
```

- The reconcilers depend only on this interface. They never invoke `limactl`. The adapter is the sole production implementation. Tests use fakes.
- Instance data is upstream's `limatype.Instance`, what `limactl list --json` marshals.
  - The agent reads instances in-process via Lima's `pkg/store`.
  - Broken instances report their errors in `Instance.Errors`.
- Agent and adapter share the wire types (`StartRequest`, `InstanceStatus`) from `cloud/limactl`.
- `Prepare` creates an instance from the template, fills the host download cache, then deletes it without booting. See the [LimaVMTemplate controller](../04_internals/01_limavmtemplate.md).

## Request flow

Machine provisioning walks the whole chain: a status check finds no instance, the template resolves to YAML, `Start` returns `202`, and the reconciler polls `GetStatus` until the instance reports `Running` and reports addresses. The interaction across real components is drawn in [LimaMachine](../04_internals/02_limamachine.md).

## Install and autostart

`limactl-agent install` registers the agent with the host service manager and starts it. Both registrations are user services set to run at load.
- macOS: launchd, job label `com.github.cluster-api-provider-lima.agent`, plist at `~/Library/LaunchAgents/`.
- Linux: systemd user unit `limactl-agent` at `~/.config/systemd/user/`.
Install stops and removes an existing registration before writing the new one. It resolves `limactl` and qemu from PATH and passes both to the unit.
With `--provider`, install scaffolds the `InfrastructureProvider` CR into `--namespace` (default `cali-system`), creating the namespace when missing. `limactl-agent uninstall` stops and removes the registration.
Host package requirements (qemu, privileged network helpers) are listed in [Prerequisites](../01_getting_started/01_prerequisites.md).

`vmType` flows into the instance via `StartRequest.TemplateYAML`, rendered by Lima's own marshaller in `marshalLimaTemplate`.

## Deployment topologies

All topologies use the same manager and adapter. They differ only in how the pod reaches `/tmp/lima-agent`.

### kind cluster (macOS primary dev setup)

`deploy/kind-config.yaml` bind-mounts the socket into the node at the same path, and the manager pod mounts it from the node. Host, node and pod all agree on one socket location.

```mermaid
flowchart LR
    POD["manager pod"] --> M["hostPath /tmp/lima-agent"] --> AGENT["limactl-agent"] --> L["limactl"] --> VM["VM"]
```

`make deploy` automates the loop: kind cluster → build/load image → start agent → apply manager. On the host the manager uses the identical socket path. `make run` starts the agent if needed.

> **Warning:** The agent runs as the normal user. Lima refuses root.

## Security model

- No authentication. The socket file mode makes filesystem permissions the access control.
- Instance names are derived from the owning object, never taken raw from user input. The agent rejects names containing path separators.

## Cluster endpoint: LB VM and DNS

Each CAPI cluster gets a dedicated HAProxy VM (`<namespace>-<cluster>-lb`) that fronts the control plane on `:6443`. The controller keeps in-cluster DNS resolution in sync with it. The full explanation lives in [Networking → The load balancer VM](02_networking.md#the-load-balancer-vm), with [Guest DNS](02_networking.md#guest-dns) and [in-cluster resolution](02_networking.md#in-cluster-resolution-service-endpointslice-coredns-rewrite).

## Async semantics

Agent operations are asynchronous: VM lifecycle takes minutes. The agent tracks the last operation per instance in memory. Nothing is persisted. After a restart clients re-derive state from Lima's store. `ErrBusy` (requeue) replaces blocking. Only a delete preempts an in-flight operation. Anything else in flight answers `409`, which the adapter maps to `ErrBusy`. History lives in the controller's reconcile loop, which polls `GetStatus`.

Related: [Prerequisites](../01_getting_started/01_prerequisites.md),
[Installation](../01_getting_started/02_installation.md),
[Networking](02_networking.md),
[Internals](../04_internals/00.md),
[Developer guide](../03_developer/index.md).