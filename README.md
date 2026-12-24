# cluster-api-provider-lima
LIMA based VM infrastructure provider for CAPI

This is a work in progress. The provider provisions Lima
(https://lima-vm.io) virtual machines through **lima-agent**, a service
running inside a dedicated agent VM, in the same way the Docker
infrastructure provider (CAPD) provisions containers through the Docker
daemon.

See [architecture.md](architecture.md) for the full design.

## Getting started

Requirements: Go 1.27+, `limactl` >= 2.0 on the host, `kubectl`,
`kustomize`, `kind` (for local development), Docker (for the manager
image).

```sh
# Generate deepcopy code and manifests
make generate manifests

# Build the manager and the agent binaries
make build build-agent build-limactl-agent

# Run unit tests
make test

# Full dev loop: kind cluster + CAPI operator (core and kubeadm providers
# via helm) + image + agent VM + controller
make deploy

# Or run the manager directly against the cluster in ~/.kube/config
# (bootstraps the agent VM if needed)
make run
```

The manager requires the agent VM; the single integration point is the
agent endpoint. By default the manager uses the agent VM's fixed address
(`http://192.168.105.77:9785`), which kind pods reach through the host's
routing; override it with `LIMA_AGENT_ENDPOINT` if needed.

The fast dev-loop test provisions the example cluster to the reachable
state, scales it and deletes it, confirming the host is left clean; it
fails fast with diagnostics and cleans up on any failure:

```sh
make e2e
```

On failure, a crust-gather archive is pushed to an OCI registry and can
be served locally for debugging (see
[test/helpers/README.md](test/helpers/README.md)).

The agent VM is the same on every platform: Lima port-forwards the
agent's port to the host loopback, and the agent VM's fixed address is
routable from the host and from kind pods, so no per-platform endpoint
configuration is needed.

Handy targets:

```sh
make agent-start    # bootstrap the agent VM (idempotent)
make agent-stop     # stop the agent VM
make agent-delete   # delete the agent VM and its host artifacts
```