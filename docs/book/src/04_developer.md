# Developer guide

[[_TOC_]]

## Requirements

Go 1.27+, the [host prerequisites](01_prerequisites.md) (`limactl` >=
2.0), `kubectl`, `kustomize`, `kind` (for local development), Docker
(for the manager image).

## Dev loop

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

The manager requires a running limactl-agent and talks to it over the
Unix socket described in [Architecture](02_architecture.md#overview);
nothing to configure.

The fast dev-loop test provisions [the example cluster](07_example_cluster.md)
to the reachable state, scales it and deletes it, confirming the host is
left clean; it fails fast with diagnostics and cleans up on any failure:

```sh
make e2e
```

On failure, a [crust-gather](https://github.com/crust-gather/crust-gather) archive is pushed to an OCI registry and can
be served locally for debugging (see
[test/helpers/README.md](https://github.com/Danil-Grigorev/cluster-api-provider-lima/blob/main/test/helpers/README.md)).

The dev kind cluster mounts the agent socket into the node and pod
(see [Architecture → Deployment topologies](02_architecture.md#deployment-topologies)).
kind only bind-mounts an existing path, so the agent must be running
before the kind cluster is created (`make kind-cluster` and `make deploy`
start it first):

```sh
make agent-start
kind create cluster --name=cluster-api-provider-lima --config=deploy/kind-config.yaml
```

Targets:

```sh
make agent-start   # start the host agent (idempotent)
make agent-stop    # stop it
```

## Building the docs book

```sh
make -C docs/book serve   # local preview at localhost:3000
make -C docs/book build   # build into docs/book/book
make -C docs/book clean
```

The mdbook toolchain is pinned and installed by `scripts/ci-install-mdbook.sh`
into `tools/bin`; see [docs/book/README.md](https://github.com/Danil-Grigorev/cluster-api-provider-lima/blob/main/docs/book/README.md).