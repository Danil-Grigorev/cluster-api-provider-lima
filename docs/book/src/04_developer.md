# Developer guide

[[_TOC_]]

## Requirements

Go 1.27+, `limactl` >= 2.0 on the host, `kubectl`,
`kustomize`, `kind` (for local development), Docker (for the manager
image).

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
[test/helpers/README.md](https://github.com/Danil-Grigorev/cluster-api-provider-lima/blob/main/test/helpers/README.md)).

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

## Building the docs book

```sh
make -C docs/book serve   # local preview at localhost:3000
make -C docs/book build   # build into docs/book/book
make -C docs/book clean
```

The mdbook toolchain is pinned and installed by `scripts/ci-install-mdbook.sh`
into `tools/bin`; see [docs/book/README.md](https://github.com/Danil-Grigorev/cluster-api-provider-lima/blob/main/docs/book/README.md).