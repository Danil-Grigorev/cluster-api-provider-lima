# cluster-api-provider-lima
LIMA based VM infrastructure provider for CAPI

This is a work in progress. The provider provisions Lima
(https://lima-vm.io) virtual machines through `limactl`, in the same
way the Docker infrastructure provider (CAPD) provisions containers.

## Architecture

- `api/v1beta1` — CRDs in the `infrastructure.x-k8s.io` group:
  `LimaCluster`, `LimaMachine`, `LimaMachineTemplate`.
- `cloud/limactl` — a client that manages Lima instances by invoking
  the `limactl` binary (start/stop/delete/list).
- `controllers` — reconcilers that provision/delete Lima instances for
  `LimaMachine` objects created by the Cluster API core controllers.
- `config` — kustomize manifests (CRDs, RBAC, manager).

## Getting started

Requirements: Go 1.26+, `limactl` >= 2.0, `kubectl`, `kustomize`,
`kind` (for local development).

```sh
# Generate deepcopy code and manifests
make generate manifests

# Build the manager
make build

# Run unit tests
make test

# Deploy to a local kind cluster
make deploy
```

## Roadmap

- [ ] Wire the provider into CAPI core controllers (MachineSet ->
      LimaMachine -> Lima instance) via `sigs.k8s.io/cluster-api`.
- [ ] Defaulting/conversion webhooks for `LimaMachineTemplate`.
- [ ] envtest-based integration tests.
- [ ] Provider image + `clusterctl` release automation.