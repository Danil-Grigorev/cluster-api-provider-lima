# Test helpers

`helpers.go` collects a [crust-gather](https://github.com/crust-gather/crust-gather) archive of cluster state and pushes it to an OCI registry, so failed e2e runs are debuggable locally after the cluster is gone.

## Collection

A `ReportAfterEach` hook calls `helpers.RunArchiveCollection` on any spec failure. No-op unless `RUN_NAME` is set; `make e2e` sets `capi-e2e`, overridable:

```sh
RUN_NAME=my-feature make e2e
```

On failure the helper installs the crust-gather helm chart (`oci://ghcr.io/crust-gather/crust-gather`) as a job that gathers and pushes the cluster state.

`helpers.RunChildArchiveCollection` also collects the workload cluster: reads kubeconfig from the `<cluster>-kubeconfig` secret, installs the same chart there, tags the archive `-child`. No-op if the secret is absent. Environment:

| Variable       | Default                              | Purpose                            |
| -------------- | ------------------------------------ | ---------------------------------------- |
| `RUN_NAME`     | `capi-e2e`                          | Required; enables collection.          |
| `ARCHIVE_REF`  | `ghcr.io/danil-grigorev/lima-gather` | OCI repository for the archive.        |
| `TEST_PACKAGE` | `e2e`                               | Package name used in the tag.          |
| `TEST_RUNNER`  | `ginkgo`                            | Runner name used in the tag.           |
| `GITHUB_ACTOR` | —                                    | Push credentials (optional).          |
| `GITHUB_TOKEN` | —                                    | Push token (optional).               |
| `KUBECONFIG`   | kube default                        | Kubeconfig for collection.            |

Tag form: `<package>-<run-name>-<timestamp>`. Job failures include the tail of the crust-gather pod logs.

## Debugging an archive

Serve it read-only as a Kubernetes-like API server after the cluster is removed. Install crust-gather first, then:

```sh
crust-gather serve -r ghcr.io/danil-grigorev/lima-gather:<tag> &
```

Now any `kubectl` command works against the snapshot:

```sh
kubectl get clusters,machines,limamachines -A
kubectl describe machinedeployment -n <namespace>
kubectl get events -A --sort-by=.metadata.creationTimestamp
```

No local binary? Run from a container (serve API on port 9095):

```sh
docker run --rm -i -p 9095:9095 \
  -v "${KUBECONFIG:-$HOME/.kube/config}:/home/nonroot/.kube/config:rw" \
  ghcr.io/crust-gather/crust-gather serve -r ghcr.io/danil-grigorev/lima-gather:<tag> &
```