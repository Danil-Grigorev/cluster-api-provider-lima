# E2E debugging

When an e2e spec fails, the test helpers collect a [crust-gather](https://github.com/crust-gather/crust-gather) archive of cluster state and push it to an OCI registry. The archive stays available after the cluster is gone.

## Collection

A `ReportAfterEach` hook calls `helpers.RunArchiveCollection` and `helpers.RunChildArchiveCollection` on spec failure. Both return without collecting when `RUN_NAME` is unset. `make e2e` sets `RUN_NAME` to `capi-e2e`. Override the run name:

```sh
RUN_NAME=my-feature make e2e
```

On failure, the helper installs the crust-gather Helm chart (`oci://ghcr.io/crust-gather/crust-gather`) as a job and pushes the archive to `ARCHIVE_REF`.

`helpers.RunChildArchiveCollection` also collects the workload cluster. It reads the kubeconfig from the `<cluster>-kubeconfig` secret, installs the same chart into the workload cluster, and tags the archive with `-child`. It skips collection when the secret is absent.

| Variable | Default | Purpose |
|---|---|---|
| `RUN_NAME` | none | Required for collection. |
| `ARCHIVE_REF` | `ghcr.io/danil-grigorev/lima-gather` | OCI repository for the archive. |
| `TEST_PACKAGE` | `e2e` | Package name used in the tag. |
| `KUBECONFIG` | default kubeconfig | Kubeconfig used for collection. |
| `GITHUB_ACTOR` | none | Push username, optional. |
| `GITHUB_TOKEN` | none | Push token, optional. |

Tag form: `<ARCHIVE_REF>:<package>-<run-name>-<timestamp>`. Failure output includes the tail of the crust-gather pod logs.

## Debugging an archive

Serve the archive as a Kubernetes-like API server after the cluster is removed. Install crust-gather first, then:

```sh
crust-gather serve -r ghcr.io/danil-grigorev/lima-gather:<tag> &
```

Use `kubectl` against the snapshot:

```sh
kubectl get clusters,machines,limamachines -A
kubectl describe machinedeployment -n <namespace>
kubectl get events -A --sort-by=.metadata.creationTimestamp
```

Run the same server in a container if crust-gather is not installed locally. The API serves on port 9095:

```sh
docker run --rm -i -p 9095:9095 \
  -v "${KUBECONFIG:-$HOME/.kube/config}:/home/nonroot/.kube/config:rw" \
  ghcr.io/crust-gather/crust-gather serve -r ghcr.io/danil-grigorev/lima-gather:<tag> &
```
