# cluster-api-provider-lima

CAPI infrastructure provider for Lima VMs (CALI). A host-side daemon, `limactl-agent`, manages Lima over a Unix socket.

## Quickstart

Install the host agent and provider CR using [Installation](01_getting_started/02_installation.md). A [LimaVMTemplate](02_concepts/03_vm_templates.md) is optional. The default Lima template works without one.

Create the cluster resources and scale up with [Example cluster](02_concepts/04_example_cluster.md).
