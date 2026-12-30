# cluster-api-provider-lima

CAPI infrastructure provider for Lima VMs. A host-side daemon, limactl-agent, manages Lima over a Unix socket — same shape as CAPD with Docker. See the [docs book](https://danil-grigorev.github.io/cluster-api-provider-lima/) ([architecture](https://danil-grigorev.github.io/cluster-api-provider-lima/02_concepts/01_architecture.html)) for the design.

## Installation

```sh
curl -sSL https://raw.githubusercontent.com/Danil-Grigorev/cluster-api-provider-lima/main/install.sh | sh
limactl-agent install --provider
```

`--provider` scaffolds the `InfrastructureProvider` CR; the agent socket is mounted by the provider itself, nothing to configure:

```yaml
apiVersion: operator.cluster.x-k8s.io/v1alpha2
kind: InfrastructureProvider
metadata:
  name: lima
  namespace: cali-system
spec:
  version: vX.Y.Z
  fetchConfig:
    oci: ghcr.io/danil-grigorev/cluster-api-provider-lima-provider-manifests:vX.Y.Z
```

With the Cluster API Operator installed, the provider comes from OCI; no clusterctl. Socket path is fixed at `/tmp/lima-agent/agent.sock`. Tagged builds stamp their git tag into the agent, untagged trees use `latest`. Upgrade by bumping `spec.version`.

## Getting started

Requirements: Go 1.27+, `limactl` 2.x, `kubectl`, `kustomize`, `kind`, Docker.

```sh
make generate manifests   # deepcopy code and manifests
make build build-agent    # manager and host-side agent
make test                 # unit tests
make deploy               # dev loop: host agent + kind + CAPI operator + image + controller
make run                  # run against ~/.kube/config
```

The dev kind cluster bind-mounts the socket directory under the same path ([deploy/kind-config.yaml](deploy/kind-config.yaml), [config/manager/manager.yaml](config/manager/manager.yaml)).

`make e2e` provisions the example cluster, scales and deletes it, checking the host is left clean. Failures produce a crust-gather archive in an OCI registry, see [E2E debugging](docs/book/src/03_developer/01_e2e_debugging.md).

Other targets:

```sh
make agent-start          # start the host agent (idempotent)
make agent-stop           # stop it
make clean-env            # stop the agent, delete the kind cluster
```