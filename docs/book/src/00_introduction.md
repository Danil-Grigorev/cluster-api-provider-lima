# cluster-api-provider-lima

[[_TOC_]]

CAPI infrastructure provider for Lima VMs. A host-side daemon,
limactl-agent, manages Lima over a Unix socket. It has the same shape as CAPD
with Docker.

## Quickstart

The provider installs into whatever [Cluster API](https://cluster-api.sigs.k8s.io/)
management cluster you have. The host agent and the [provider CR](https://cluster-api-operator.sigs.k8s.io/user/concepts)
go in with two commands — see [Installation](03_installation.md). Creating a `LimaVMTemplate` is
optional. Sane defaults work without one (see
[VM templates](06_vm_templates.md)).

Then create the cluster resources and scale up. The full annotated
topology lives in [example cluster](07_example_cluster.md).

Related chapters: [Prerequisites](01_prerequisites.md),
[Installation](03_installation.md),
[Architecture](02_architecture.md),
[Developer guide](04_developer.md),
[Networking](05_networking.md),
[VM templates](06_vm_templates.md),
[Example cluster](07_example_cluster.md).