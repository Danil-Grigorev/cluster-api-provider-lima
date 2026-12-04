# cluster-api-provider-lima
LIMA based VM infrastructure provider for CAPI

This is a work in progress. The provider provisions Lima
(https://lima-vm.io) virtual machines through a host-side **lima-agent**,
in the same way the Docker infrastructure provider (CAPD) provisions
containers through the Docker daemon.

See [architecture.md](architecture.md) for the full design.

## Components

- `api/v1beta1` — CRDs in the `infrastructure.x-k8s.io` group:
  `LimaCluster`, `LimaMachine`, `LimaMachineTemplate`.
- `cloud/limactl` — the provider's contract: the `Client` interface,
  `Instance`/`StartOptions` types, and the wire-protocol types shared
  with the agent.
- `cloud/limactl/adapter` — the only `Client` implementation: routes
  requests to the host-side lima-agent over a Unix socket or HTTP.
- `cmd/lima-agent` — the host-side daemon that executes `limactl` on
  behalf of the manager (the "Docker daemon" of this provider).
- `controllers` — reconcilers that provision/delete Lima instances for
  `LimaMachine` objects created by the Cluster API core controllers.
- `config`, `deploy` — kustomize manifests and kind development setup.

## Getting started

Requirements: Go 1.27+, `limactl` >= 2.0 on the host, `kubectl`,
`kustomize`, `kind` (for local development), Docker (for the manager
image).

```sh
# Generate deepcopy code and manifests
make generate manifests

# Build the manager and the host-side agent
make build build-agent

# Run unit tests
make test

# Full dev loop: kind cluster + image + host agent + controller
make deploy

# Or run the manager directly against the cluster in ~/.kube/config
# (starts the host agent if needed)
make run
```

The manager requires a running lima-agent; the single integration point
is the agent endpoint (env var or flag):

```sh
# env var
LIMA_AGENT_ENDPOINT=http://host.docker.internal:7788   # macOS / Docker Desktop
LIMA_AGENT_ENDPOINT=unix:///lima-agent/agent.sock      # Linux host

# or flag
./bin/manager --lima-agent-endpoint=unix:///lima-agent/agent.sock \
  --lima-agent-token=$(cat ~/.lima-agent-token)
```

Handy targets:

```sh
make agent-start   # start the host agent (idempotent)
make agent-stop    # stop it
make agent-token   # (re)create ~/.lima-agent-token
```

## Roadmap

- [ ] Wire the provider into CAPI core controllers (MachineSet ->
      LimaMachine -> Lima instance) via `sigs.k8s.io/cluster-api`.
- [ ] RBAC for the in-cluster ServiceAccount (config/rbac/role.yaml has
      the generated rules; needs binding into config/default).
- [ ] Defaulting/conversion webhooks for `LimaMachineTemplate`.
- [ ] envtest-based integration tests.
- [ ] Provider image + `clusterctl` release automation.