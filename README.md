# cluster-api-provider-lima
LIMA based VM infrastructure provider for CAPI

This is a work in progress. The provider provisions Lima
(https://lima-vm.io) virtual machines through a host-side **limactl-agent**,
in the same way the Docker infrastructure provider (CAPD) provisions
containers through the Docker daemon.

See [architecture.md](architecture.md) for the full design.

## Installation

Install the host-side agent and scaffold the provider in two commands:

```sh
curl -sSL https://raw.githubusercontent.com/Danil-Grigorev/cluster-api-provider-lima/main/install.sh | sh
manager agent install --provider
```

`manager agent install` registers the agent (the `agent` subcommand of
the manager binary) with the host service manager (autostart);
`--provider` additionally scaffolds the `InfrastructureProvider` CR. With
the Cluster API Operator installed, the provider is then managed from OCI
— no clusterctl involved. The agent serves a Unix socket at a fixed path
(`/tmp/lima-agent.sock`); the manager pod mounts it at
`/var/run/lima-agent.sock`, so no endpoint configuration is needed:

```yaml
apiVersion: operator.cluster.x-k8s.io/v1alpha2
kind: InfrastructureProvider
metadata:
  name: lima
spec:
  version: v0.2.0
  fetchConfig:
    oci: ghcr.io/danil-grigorev/cluster-api-provider-lima-provider-manifests:v0.2.0
  deployment:
    containers:
      - name: manager
        volumeMounts:
          - name: agent-socket
            mountPath: /var/run/lima-agent.sock
```

Upgrade = bump `spec.version`. The scaffolded CR pins
`spec.version` and the OCI bundle tag to the same value: released binaries
stamp the release tag, dev builds stamp the current git tag, falling back to
the moving `latest` bundle tag when the tree is untagged.

At install time the agent discovers `limactl` (baked into the service unit as
`--limactl`) and looks for the host-arch `qemu-system-*` binary; when found,
its directory is prepended to the service unit's default `PATH` so the
launchd-started daemon can spawn qemu VMs. Both are best-effort: when either
is missing a warning is logged and the install proceeds. The `vz` driver
needs no external binary. Without `qemu-system-*`, qemu VMs fail to start —
install qemu (for example
`brew install qemu`) or set `vmType: vz` in your LimaVMTemplate.

## Getting started

Requirements: Go 1.27+, `limactl` >= 2.0 on the host, `kubectl`,
`kustomize`, `kind` (for local development), Docker (for the manager
image).

```sh
# Generate deepcopy code and manifests
make generate manifests

# Build the manager (the agent is its `agent` subcommand)
make build

# Run unit tests
make test

# Full dev loop: kind cluster + CAPI operator (core and kubeadm providers
# via helm) + image + host agent + controller
make deploy

# Or run the manager directly against the cluster in ~/.kube/config
# (starts the host agent if needed)
make run
```

The manager requires a running agent on the host; the single integration
point is its Unix socket at the fixed path `/tmp/lima-agent.sock`, mounted
into the kind node and the manager pod (see `deploy/kind-config.yaml`).

The fast dev-loop test provisions the example cluster to the reachable
state, scales it and deletes it, confirming the host is left clean; it
fails fast with diagnostics and cleans up on any failure:

```sh
make e2e
```

On failure, a crust-gather archive is pushed to an OCI registry and can
be served locally for debugging (see
[test/helpers/README.md](test/helpers/README.md)).

The kind config mounts the host socket into the node, so the setup is
the same on macOS and Linux:

```sh
kind create cluster --name=cluster-api-provider-lima --config=deploy/kind-config.yaml
bin/manager agent
```

Handy targets:

```sh
make agent-start   # start the host agent (idempotent)
make agent-stop    # stop it
```