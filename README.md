# cluster-api-provider-lima

CAPI infrastructure provider for Lima VMs. The controller manager runs in-cluster and drives Lima instances through limactl-agent, a small host-side daemon speaking a Unix socket — same shape CAPD uses for containers via the Docker daemon. Work in progress; [architecture.md](architecture.md) carries the full design.

## Installation

Two commands install the host agent and scaffold the provider:

```sh
curl -sSL https://raw.githubusercontent.com/Danil-Grigorev/cluster-api-provider-lima/main/install.sh | sh
limactl-agent install --provider
```

`limactl-agent install` registers the agent with the host service manager (a launchd LaunchAgent on macOS, a systemd user unit on Linux) and starts it. `--provider` scaffolds the `InfrastructureProvider` CR, which host-mounts the agent socket directory into the manager container:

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
  deployment:
    containers:
      - name: manager
        volumeMounts:
          - name: agent-socket
            mountPath: /tmp/lima-agent
    template:
      spec:
        volumes:
          - name: agent-socket
            hostPath:
              path: /tmp/lima-agent
              type: DirectoryOrCreate
```

With the Cluster API Operator installed, the provider comes from OCI afterward; no clusterctl involved. The socket path is fixed at `/tmp/lima-agent/agent.sock`, so there's no endpoint to configure — no env vars, no Secret. Tagged builds stamp their git tag into the agent; untagged trees fall back to the moving `latest` bundle tag. The scaffolded CR pins `spec.version` and the OCI bundle tag to the same value. Upgrade means bumping `spec.version`.

At install time the agent discovers `limactl` and a host-arch `qemu-system-*` binary, and prepends their directories to the service unit's default `PATH` so the service manager can spawn qemu VMs. Both are best-effort: a missing binary logs a warning and the install proceeds. The `vz` driver needs no external binary. Without `qemu-system-*`, qemu VMs fail to start, so install qemu (for example `brew install qemu`) or set `vmType: vz` in your LimaVMTemplate.

## Getting started

Requirements: Go 1.27+, `limactl` 2.x on the host, `kubectl`, `kustomize`, `kind` (local development), Docker (manager image).

```sh
make generate manifests   # deepcopy code and manifests
make build build-agent    # manager and host-side agent
make test                 # unit tests
make deploy               # full dev loop: host agent + kind + CAPI operator + image + controller
make run                  # or run the manager against ~/.kube/config (starts the host agent if needed)
```

The manager dials `/tmp/lima-agent/agent.sock` and nothing else; there's no endpoint to wire up. In the dev kind cluster the socket directory is bind-mounted into the node under the same path ([deploy/kind-config.yaml](deploy/kind-config.yaml)), and the manager pod mounts it from the node ([config/manager/manager.yaml](config/manager/manager.yaml)). `kind-cluster` depends on `agent-start` for exactly that reason: the socket must exist before the node starts. The release overlay additionally patches `hostNetwork: true` onto the manager deployment ([config/release/release-patch.yaml](config/release/release-patch.yaml)).

The fast dev-loop test provisions the example cluster to the reachable state, scales it and deletes it, confirming the host is left clean. It fails fast with diagnostics and cleans up on any failure:

```sh
make e2e
```

On failure a crust-gather archive is pushed to an OCI registry and can be served locally for debugging (see [test/helpers/README.md](test/helpers/README.md)). The archive tag carries the `RUN_NAME` identity, `capi-e2e` by default:

```sh
RUN_NAME=my-feature make e2e
```

Handy targets:

```sh
make agent-start   # start the host agent (idempotent)
make agent-stop    # stop it
make clean-env     # stop the agent and delete the kind cluster
```