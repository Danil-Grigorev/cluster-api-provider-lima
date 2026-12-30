# E2E debugging

When an e2e spec fails, the test helpers collect a [crust-gather](https://github.com/crust-gather/crust-gather) archive of cluster state and push it to an OCI registry. The archive stays available after the cluster is gone.

## Collection

A `ReportAfterEach` hook runs on any spec failure and calls `helpers.RunArchiveCollection` and `helpers.RunChildArchiveCollection`. Both are no-ops unless `RUN_NAME` is set. `make e2e` defaults `RUN_NAME` to `capi-e2e`, so collection runs by default. Override the run name:

```sh
RUN_NAME=my-feature make e2e
```

On failure the helper installs the crust-gather helm chart (`oci://ghcr.io/crust-gather/crust-gather`) as a job that gathers cluster state and pushes the archive to the repository in `ARCHIVE_REF`.

`helpers.RunChildArchiveCollection` also collects the workload cluster. It reads the kubeconfig from the `<cluster>-kubeconfig` secret, installs the same chart into the workload cluster, and tags the archive `-child`. It skips collection when the secret is absent.

| Variable | Default | Purpose |
| --- | --- | --- |
| `RUN_NAME` | none | required, enables collection |
| `ARCHIVE_REF` | `ghcr.io/danil-grigorev/lima-gather` | OCI repository for the archive |
| `TEST_PACKAGE` | `e2e` | package name used in the tag |
| `KUBECONFIG` | kube default | kubeconfig used for collection |
| `GITHUB_ACTOR` | none | push username (optional) |
| `GITHUB_TOKEN` | none | push token (optional) |

Tag form: `<ARCHIVE_REF>:<package>-<run-name>-<timestamp>`. Failure output includes the tail of the crust-gather pod logs.

## Debugging an archive

Serve the archive read-only as a Kubernetes-like API server after the cluster is removed. Install crust-gather first, then:

```sh
crust-gather serve -r ghcr.io/danil-grigorev/lima-gather:<tag> &
```

Any `kubectl` command now works against the snapshot:

```sh
kubectl get clusters,machines,limamachines -A
kubectl describe machinedeployment -n <namespace>
kubectl get events -A --sort-by=.metadata.creationTimestamp
```

No local binary? Run from a container. The API serves on port 9095:

```sh
docker run --rm -i -p 9095:9095 \
  -v "${KUBECONFIG:-$HOME/.kube/config}:/home/nonroot/.kube/config:rw" \
  ghcr.io/crust-gather/crust-gather serve -r ghcr.io/danil-grigorev/lima-gather:<tag> &
```