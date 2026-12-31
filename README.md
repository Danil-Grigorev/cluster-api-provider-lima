# cluster-api-provider-lima

CAPI infrastructure provider for Lima VMs. A host-side daemon, limactl-agent, manages Lima over a Unix socket.

## Install

```sh
curl -sSL https://raw.githubusercontent.com/Danil-Grigorev/cluster-api-provider-lima/main/install.sh | sh
limactl-agent install --provider
```

`--provider` applies the `InfrastructureProvider` CR, fetched from OCI. No clusterctl. The [installation chapter](https://danil-grigorev.github.io/cluster-api-provider-lima/01_getting_started/02_installation.html) covers prerequisites and the CR manifest.

## Docs

The [docs book](https://danil-grigorev.github.io/cluster-api-provider-lima/) covers architecture, networking, VM templates, and the example cluster.

## Development

Requirements: Go 1.27+, `limactl` 2.x, `kubectl`, `kustomize`, `kind`, Docker.

```sh
make deploy      # dev loop: kind cluster + CAPI operator + image + controller
make run         # manager against the cluster in ~/.kube/config
make e2e         # provision the example cluster, scale and delete it
make clean-env   # stop the agent, delete the kind cluster
```

E2E failures produce a diagnostics archive in an OCI registry. See [E2E debugging](https://danil-grigorev.github.io/cluster-api-provider-lima/03_developer/01_e2e_debugging.html).