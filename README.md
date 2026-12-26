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
limactl-agent install --provider
```

`limactl-agent install` registers the agent with the host service manager
(autostart); `--provider` additionally applies the `lima-vars` Secret and
the `InfrastructureProvider` CR. With the Cluster API Operator installed,
the provider is then managed from OCI — no clusterctl involved:

```yaml
apiVersion: infrastructure.x-k8s.io/v1alpha2
kind: InfrastructureProvider
metadata:
  name: lima
spec:
  version: v0.2.0
  fetchConfig:
    oci: ghcr.io/danil-grigorev/cluster-api-provider-lima-provider-manifests:v0.2.0
  configSecret:
    name: lima-vars
    namespace: cali-system
```

The released components.yaml always ships the literal `${LIMA_AGENT_ENDPOINT}`
placeholder — never a baked default. The `lima-vars` Secret is the single
source of truth for the endpoint:

```yaml
apiVersion: v1
kind: Secret
metadata: {name: lima-vars, namespace: cali-system}
stringData:
  LIMA_AGENT_ENDPOINT: http://127.0.0.1:9785
```

The released manager runs with `hostNetwork: true`, so
`http://127.0.0.1:9785` reaches the host agent; without hostNetwork use an
address the pods can route to (e.g. `http://host.docker.internal:9785` on
Docker Desktop, the kind network gateway on Linux). Upgrade = bump
`spec.version`.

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

# Full dev loop: kind cluster + CAPI operator (core and kubeadm providers
# via helm) + image + host agent + controller
make deploy

# Or run the manager directly against the cluster in ~/.kube/config
# (starts the host agent if needed)
make run
```

The manager requires a running limactl-agent; the single integration point
is the agent endpoint, configured by environment variable:

```sh
LIMA_AGENT_ENDPOINT=http://host.docker.internal:9785   # macOS / Docker Desktop
LIMA_AGENT_ENDPOINT=http://172.18.0.1:9785             # Linux / kind (gateway IP)
```

The fast dev-loop test provisions the example cluster to the reachable
state, scales it and deletes it, confirming the host is left clean; it
fails fast with diagnostics and cleans up on any failure:

```sh
make e2e
```

On failure, a crust-gather archive is pushed to an OCI registry and can
be served locally for debugging (see
[test/helpers/README.md](test/helpers/README.md)).

On Linux the whole dev setup differs in two ways: the agent must listen
on an address reachable from the kind network (it can't use
`127.0.0.1`, since pods can't reach the host's loopback), and the
controller uses the kind network's gateway IP instead of
`host.docker.internal`:

```sh
# macOS
kind create cluster --name=cluster-api-provider-lima --config=deploy/kind-config.yaml
bin/limactl-agent --listen 127.0.0.1:9785
# controller endpoint: http://host.docker.internal:9785

# Linux
kind create cluster --name=cluster-api-provider-lima --config=deploy/kind-config.yaml
bin/limactl-agent --listen 0.0.0.0:9785
# controller endpoint: http://172.18.0.1:9785
```

Handy targets:

```sh
make agent-start   # start the host agent (idempotent)
make agent-stop    # stop it
```