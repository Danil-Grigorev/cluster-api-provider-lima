# Test helpers

`helpers.go` collects a [crust-gather](https://github.com/crust-gather/crust-gather)
archive of the cluster state and pushes it to an OCI registry, so a failed
e2e run can be debugged locally after the cluster is gone.

## How collection is triggered

The e2e suite has a `ReportAfterEach` hook that calls
`helpers.RunArchiveCollection` whenever a spec fails. Collection is a
no-op unless the `RUN_NAME` environment variable is set; `make e2e`
sets it to `capi-e2e` by default, overridable:

```sh
RUN_NAME=my-feature make e2e
```

On failure the helper installs the crust-gather helm chart
(`oci://ghcr.io/crust-gather/crust-gather`) into the cluster as a job,
which gathers the cluster state and pushes it as an OCI archive.

`helpers.RunChildArchiveCollection` additionally collects the workload
cluster state: it reads the kubeconfig from the CAPI `<cluster>-kubeconfig`
secret, writes it to a temporary file, and installs the same chart into
the child cluster itself. The archive tag gets a `-child` suffix. It is a
no-op when the workload kubeconfig secret is absent (e.g. the failure
happened before the control plane was bootstrapped).
Configuration is read from the environment:

| Variable       | Default                                | Purpose                                    |
| -------------- | -------------------------------------- | ------------------------------------------ |
| `RUN_NAME`     | `capi-e2e` (via `make e2e`)            | Required; enables collection.              |
| `ARCHIVE_REF`  | `ghcr.io/danil-grigorev/lima-gather`   | OCI repository for the archive.            |
| `TEST_PACKAGE` | `e2e`                                  | Test package name used in the tag.         |
| `TEST_RUNNER`  | `ginkgo`                               | Test runner name used in the tag.          |
| `GITHUB_ACTOR` | —                                      | Push credentials (optional).               |
| `GITHUB_TOKEN` | —                                      | Push token (optional).                     |
| `KUBECONFIG`   | kube default                           | Kubeconfig used for collection.            |

The pushed tag has the form `<package>-<run-name>-<timestamp>`, printed
in the test log lines:

```text
collecting cluster archive: reference=ghcr.io/danil-grigorev/lima-gather:e2e-abc1234-20260215120000
archive collected successfully: reference=...
```

If the job itself fails, the error includes the tail of the crust-gather
pod logs collected by the helper's log monitor.

## Debugging an archive locally

The archive is a plain OCI artifact and can be served as a read-only
Kubernetes-like API server after the cluster is removed. Install
crust-gather first (`kubectl krew install crust-gather` or
`install.sh` from its repo), then:

```sh
crust-gather serve -r ghcr.io/danil-grigorev/lima-gather:<tag> &
```

Any `kubectl` command now works against the snapshot until serving is
stopped:

```sh
kubectl get clusters,machines,limamachines -A
kubectl describe machinedeployment -n <namespace>
kubectl get events -A --sort-by=.metadata.creationTimestamp
```

Without a local crust-gather binary, the same can be done from a
container (port 9095 is the serve API):

```sh
docker run --rm -i -p 9095:9095 \
  -v "${KUBECONFIG:-$HOME/.kube/config}:/home/nonroot/.kube/config:rw" \
  ghcr.io/crust-gather/crust-gather serve -r ghcr.io/danil-grigorev/lima-gather:<tag> &
```
Lima automatically detects listening ports inside a VM and forwards them to localhost on the host
