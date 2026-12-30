# Installation

[[_TOC_]]

Install the host-side agent and scaffold the provider in two commands:

```sh
curl -sSL https://raw.githubusercontent.com/Danil-Grigorev/cluster-api-provider-lima/main/install.sh | sh
limactl-agent install --provider
```

`limactl-agent install` registers the agent with the host service manager
(autostart); `--provider` additionally scaffolds the `InfrastructureProvider`
CR. With the Cluster API Operator installed, the provider is then managed
from OCI — no clusterctl involved. The operator merges
`spec.deployment.containers[].env` into the manager container, so the agent
endpoint is part of the CR itself — no Secret, no variable substitution:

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
        env:
          - name: LIMA_AGENT_ENDPOINT
            value: http://localhost:9785
```

The released manager runs with `hostNetwork: true`, so
`http://localhost:9785` reaches the host agent. The bundle keeps a working
default (`http://host.docker.internal:9785`), so a hand-written CR without
env wiring still starts; `limactl-agent install --provider` always overrides
it with an endpoint derived from the agent's `--listen` address (or the
chosen host:port). Upgrade = bump `spec.version`. The scaffolded CR pins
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