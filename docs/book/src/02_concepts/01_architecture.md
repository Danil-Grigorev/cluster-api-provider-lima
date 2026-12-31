# Architecture

## Overview

`cluster-api-provider-lima` (CALI) is a Cluster API infrastructure provider for [Lima](https://lima-vm.io) VMs.

Lima exposes instances through `limactl` and files under `~/.lima`. CALI fills the gap with `limactl-agent`, a host-side service that exposes the required operations over a Unix socket. The controller does not invoke `limactl` directly.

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

The adapter connects to the agent at `/tmp/lima-agent/agent.sock`. The dev kind node uses the same path.

## Components

| Component | Location | Role |
|---|---|---|
| CRDs | `api/v1alpha1` | Lima API types |
| Provider contract | `cloud/limactl` | Client interface and wire types |
| Adapter | `cloud/limactl/adapter` | Socket HTTP implementation |
| limactl-agent | `cmd/limactl-agent` | Host daemon |
| Reconcilers | `controllers` | CR reconciliation |
| Manifests | `config`, `deploy` | Deployment and kind setup |

## The contract

`cloud/limactl.Client` in `cloud/limactl/limactl.go` is the seam between reconcilers and the agent.

- `GetStatus` returns instance and operation state.
- `Start` and `Prepare` start asynchronous operations.
- `Delete` stops and removes an instance.
- `WriteLBConfig` updates the load balancer configuration.
- `HostDefaults` returns host-derived defaults.

Reconcilers use this interface and do not invoke `limactl` directly. The adapter is the only production implementation. Tests use fakes.

Instance data uses upstream `limatype.Instance`. The agent reads instances through Lima's `pkg/store`. Broken instances report errors in `Instance.Errors`. The agent and adapter share wire types from `cloud/limactl`.

`Prepare` creates a throwaway instance, downloads base images, and deletes it without booting. See [LimaVMTemplate controller](../04_internals/01_limavmtemplate.md). `StartRequest.TemplateYAML` carries the rendered template from `marshalLimaTemplate`.

## Request flow

See [LimaMachine](../04_internals/02_limamachine.md) for the provisioning sequence.

## Deployment topologies

All topologies use the same manager and adapter. They differ only in how the manager pod reaches `/tmp/lima-agent`.

### kind cluster (macOS primary dev setup)

`deploy/kind-config.yaml` bind-mounts the socket file into the node at the same path, and the manager pod mounts it from the node.

```mermaid
flowchart LR
    POD[manager pod] --> SOCK["/tmp/lima-agent"]
    SOCK --> AGENT[limactl-agent]
    AGENT --> L[limactl]
    L --> VM[VM]
```

`make deploy` creates the kind cluster, installs the CAPI operator, builds and loads the image, and applies the manager. `kind-cluster` starts the agent before kind is created. `make run` starts the agent if needed.

> **Warning:** The agent runs as the normal user. Lima refuses root.

## Security model

> **Warning:** The agent has no authentication and creates its socket with mode `0666`. Use host or container isolation to restrict access.

## Cluster endpoint

Each CAPI cluster gets a dedicated HAProxy VM (`<namespace>-<cluster>-lb`) fronting the control plane on `:6443`. See [Networking](02_networking.md) for the load balancer, guest DNS, and in-cluster resolution.

## Async semantics

Agent operations are asynchronous. The agent tracks the last operation per instance in memory and re-derives instance state from Lima's store after a restart. Delete preempts an in-flight operation. Other overlapping operations return `409`, which the adapter maps to `ErrBusy` for requeue. The controller polls `GetStatus`.
