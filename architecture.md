# Architecture

## Overview

`cluster-api-provider-lima` (CALI) is a Cluster API infrastructure
provider that provisions [Lima](https://lima-vm.io) virtual machines.
It follows the shape of the Docker infrastructure provider (CAPD):
the controller never talks to the infrastructure engine directly, it
talks to a daemon-shaped component over a socket.

The key difference from CAPD: **Lima has no daemon or API of its own.**
`limactl` is a CLI that manages per-user instances through host-agent
processes and config files under `~/.lima`. CALI fills the daemon gap
with `lima-agent`, a small host-side service that exposes exactly the
operations the provider needs.

```mermaid
flowchart TB
    subgraph HOST["host"]
        AGENT["lima-agent<br/><i>the daemon: installed, running, exposed</i><br/>bearer-token auth · template allowlist · name validation"]
        LIMACTL["limactl<br/><i>must be installed here — the engine under the agent,<br/>and the only thing the agent depends on</i>"]
        VM["qemu / vz · host agents<br/>~/.lima"]
        AGENT --> LIMACTL --> VM
    end

    subgraph MGR["controller manager (kind cluster, host, or CI)"]
        REC["reconcilers"]
        ADAPTER["limactl.Client → adapter"]
        REC --> ADAPTER
    end

    ADAPTER -- "the ONLY integration point:<br/>LIMA_AGENT_ENDPOINT / --lima-agent-endpoint<br/>http://host.docker.internal:7788&nbsp;&nbsp;(macOS / Docker Desktop)<br/>http://172.18.0.1:7788&nbsp;&nbsp;(Linux, kind network gateway)" --> AGENT
```

## Components

| Component | Location | Role |
|---|---|---|
| CRDs | `api/v1beta1` | `LimaCluster`, `LimaMachine`, `LimaMachineTemplate` (group `infrastructure.x-k8s.io`) |
| Provider contract | `cloud/limactl` | `Client` interface, `StartOptions`, wire-protocol types (`StartRequest`, `StopRequest`, `InstanceStatus`, `Operation`, ...); instances are upstream `limatype.Instance` |
| Adapter | `cloud/limactl/adapter` | The **only** `Client` implementation: translates interface calls into agent API requests |
| lima-agent | `cmd/lima-agent` | Host-side daemon: reads instances in-process via Lima's `pkg/store`; runs `limactl` for start/delete and tracks async operations |
| Reconcilers | `controllers` | Provision/delete Lima instances for `LimaMachine` objects |
| Manifests | `config`, `deploy` | kustomize CRDs/RBAC/manager, kind development setup |

## The contract

`cloud/limactl.Client` is the seam everything is built around:

```go
type Client interface {
    Version(ctx) (string, error)
    List(ctx) ([]*limatype.Instance, error)
    Get(ctx, name) (*limatype.Instance, error)
    Start(ctx, StartOptions) error
    Stop(ctx, name, force bool) error
    Delete(ctx, name, force bool) error
}
```

- The **reconcilers depend only on this interface.** They never know
  whether a VM lives behind a socket, and they never invoke `limactl`.
- The **adapter** is the sole production implementation. Tests use fakes
  against the same interface.
- **Instance data is upstream's `limatype.Instance`** — the very struct
  `limactl list --json` marshals (`github.com/lima-vm/lima/v2`). The
  agent reads instances in-process through Lima's `pkg/store` (no
  subprocess, no stdout re-parsing); broken instances are reported with
  their errors in `Instance.Errors` instead of a lossy exit code.
- The **agent and adapter share the wire types** defined in
  `cloud/limactl` (`StartRequest`, `InstanceStatus`, `Operation`),
  so there is exactly one definition of the protocol.
  Start/delete still shell out to the `limactl` binary on the
  host.

There is deliberately **no local/exec implementation**: two
implementations of the same interface drift in semantics (blocking vs.
async, error shapes, timeouts), and the controller's behavior must not
depend on how it was deployed. The agent is the single way in.

## Request flow (example: machine provisioning)

1. CAPI core creates a `LimaMachine` from a `LimaMachineTemplate`.
2. `LimaMachineReconciler` calls `LimaClient.Start(ctx, StartOptions{...})`.
3. The adapter `POST /v1/instances/{name}/start` with a `StartRequest`
   (template, cpus, memory, disk).
4. The agent validates (name regex, template allowlist, non-negative
   resources), then launches `limactl start ...` asynchronously and
   returns `202` with an `Operation`. At most one operation per instance;
   a conflicting request gets `409`.
5. The adapter polls `GET /v1/instances/{name}` until the instance is
   `Running` or the operation fails (or `opTimeout`, default 15m,
   elapses) — preserving the interface's "Start blocks until running"
   semantics for the reconciler.
6. The reconciler sets `status.providerID` to `lima://<instance-name>`
   and a finalizer guards deletion.

## Deployment topologies

All topologies use the same manager and the same adapter; only the
endpoint differs.

### kind cluster on macOS (Docker Desktop) — primary dev setup

```mermaid
flowchart LR
    POD["manager pod"] -- HTTP --> GD["host.docker.internal:7788"] --> AG["lima-agent"] --> L["limactl"] --> VM["VM"]
```

`make deploy` automates the whole loop: kind cluster → build/load image
→ start agent (token at `~/.lima-agent-token`) → create secret → apply
manager. The agent must run as the normal user (Lima refuses root).

### kind cluster on Linux

Same kind config on both platforms. The difference: on Linux, kind pods
can't reach the host's loopback, so the agent can't listen on
`127.0.0.1`; it listens on an address visible from the kind network, and
the controller uses the network's gateway IP instead of
`host.docker.internal`.

```mermaid
flowchart LR
    POD["manager pod"] -- HTTP --> GW["172.18.0.1:7788<br/><i>kind network gateway</i>"] --> AG["lima-agent"] --> L["limactl"] --> VM["VM"]
```

```sh
kind create cluster --name=cluster-api-provider-lima --config=deploy/kind-config.yaml
bin/lima-agent --listen 0.0.0.0:7788 --token-file ~/.lima-agent-token
```

Caveats:

- `172.18.0.1` is the usual gateway, not a guaranteed one — verify with
  `docker network inspect kind` if the controller can't connect.
- `0.0.0.0` exposes the agent to the LAN; keep the token on. Listening on
  `172.18.0.1:7788` instead avoids that, but the kind cluster must exist
  before the agent starts.
- A host firewall (ufw, firewalld) may need to allow port 7788 from the
  Docker network.

### Manager on the host itself

Identical to macOS — the manager runs on the host and reaches the
agent over loopback (`http://127.0.0.1:7788`). `make run` starts the
agent if needed.

## Security model

- The agent can start/destroy VMs; it requires a **bearer token**
  (constant-time compare) whenever it listens on TCP.
- Instance names are validated (`^[a-z0-9][a-z0-9-]{0,62}$`) and only
  **allowlisted templates** can create new instances. Arbitrary
  `limactl` arguments are never accepted.
- The agent runs as the normal user, refuses root, and binds loopback
  by default.
- Token distribution: `~/.lima-agent-token` on the host → Kubernetes
  secret → manager (`LIMA_AGENT_TOKEN` env or `--lima-agent-token` flag).

## Naming

Lima instance names must match the agent's regex, so names are derived
deterministically from the owning object: `<namespace>-<name>`,
lowercased, sanitized, truncated to 63 chars with a hash suffix when
longer (`cloud/limactl.SanitizeInstanceName`). The namespace prefix
prevents collisions between clusters sharing one host. Provider IDs
follow `lima://<instance-name>`.

## Async semantics

Agent operations (start/delete) are asynchronous by design: VM
lifecycle operations take minutes. The agent tracks the last operation
per instance in memory; the adapter's `wait` loop polls until settled.
Operation history is not persisted — after an agent restart, clients
re-derive state from `limactl list` (the instance record is the source
of truth).

## Cluster endpoint: HAProxy load balancer VM

A CAPI cluster needs a single stable endpoint for its API server. CAPD
solves this with a dedicated HAProxy **container** per cluster (cluster-api
repo, `test/infrastructure/docker/internal/`): image `kindest/haproxy`,
config generated from a Go template (never a ConfigMap), backends = the
control-plane containers' IPs on `:6443`, re-rendered and `SIGHUP`-reloaded
whenever control-plane membership changes, published on the host (6443 +
stats on 8404). The machine containers themselves contain no LB component.

We follow the same shape, with the LB as a **Lima VM** instead of a
container:

```mermaid
flowchart LR
    subgraph host["host"]
        subgraph lbc["Lima VM: <cluster>-lb"]
            HAP["haproxy<br/>frontend :6443, stats :8404<br/>httpchk GET /healthz"]
        end
        subgraph cp0["Lima VM: control plane 0"]
            API0["kube-apiserver :6443"]
        end
        subgraph cp1["Lima VM: control plane N"]
            API1["kube-apiserver :6443"]
        end
        HAP -- "backend: <vm-ip>:6443" --> API0
        HAP --> API1
    end
    KUBECTL["kubectl / external"] -- "localhost:6443 (--port-forward, loopback by default)" --> HAP
```

Design decisions:

- **One LB VM per cluster**, named `<cluster>-lb`, owned by the
  `LimaCluster` controller (created with the cluster, deleted with it).
  It is not a CAPI node — like CAPD's `ModeNone` container, it only runs
  HAProxy.
- **Config is generated by the controller**, rendered from a Go template
  with the control-plane VM list as backends (`server <name> <vm-ip>:6443
  weight 100 check`, `option httpchk GET /healthz`, stats frontend). On
  membership changes the config is re-rendered and HAProxy is reloaded
  (`SIGHUP`). No ConfigMap involvement.
- **Backends are Lima VM addresses**: unlike Docker containers, Lima VMs
  have addresses reachable from the host, so no container-network plumbing
  is needed; the LB reaches each control plane directly on `:6443`.
- **Provisioning uses the existing stack**: the LB VM is started through
  the same `limactl.Client`/adapter path as any machine. Updating the
  config inside the VM (write `haproxy.cfg`, `SIGHUP`) requires a small
  lima-agent capability (e.g. `limactl copy`/`shell` wrapper) — see
  roadmap.
- **Exposure**: the LB VM's frontend is published with Lima's
  `--port-forward`, bound to loopback by default; external exposure
  (`0.0.0.0`) is an explicit opt-in, since it publishes the Kubernetes
  API to the network (CAPD binds `0.0.0.0` by default; we are stricter).
- **No read-back dance**: CAPD verifies its config write by reading it
  back (workaround for Docker container write race, issue #10356);
  managing a VM filesystem directly removes that concern, though the
  SIGHUP-reload pattern still applies.

## Known limitations / roadmap

- RBAC for the in-cluster ServiceAccount is not wired into
  `config/default` yet.
- CAPI core integration (provider ID propagation, MachineSet flow) is
  not wired yet.
- No TLS on the agent (loopback / kind-bridge traffic only for now).
- Operation state is in-memory only.
- No webhooks yet.
- Cluster endpoint LB VM not implemented yet: `LimaCluster` controller
  owns an `<cluster>-lb` HAProxy VM; needs a lima-agent capability for
  writing config into / reloading the VM, and a decision on the LB image
  (kindest/haproxy vs. building our own).