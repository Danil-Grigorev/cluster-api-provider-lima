# cluster-api-provider-lima

CAPI infrastructure provider for Lima VMs (CALI). A host-side daemon,
limactl-agent, manages Lima over a Unix socket. It has the same shape as CAPD
It has the same shape as CAPD with Docker.

```mermaid
C4Context
title CALI context

Person(you, "You", "kubectl user")
System(capi, "Cluster API core", "management cluster")
System(cali, "CALI provider", "infrastructure provider")
System(lima, "Lima VMs", "host virtual machines")

Rel(you, capi, "manages")
Rel(capi, cali, "provisions")
Rel(cali, lima, "creates")
```

## Quickstart

The provider installs into whatever [Cluster API](https://cluster-api.sigs.k8s.io/)
management cluster you have. The host agent and the [provider CR](https://cluster-api-operator.sigs.k8s.io/user/concepts)
go in with two commands. See [Installation](01_getting_started/02_installation.md). Creating a `LimaVMTemplate` is
optional. Sane defaults work without one (see
[VM templates](02_concepts/03_vm_templates.md)).

Then create the cluster resources and scale up. The full annotated
topology lives in [example cluster](02_concepts/05_example_cluster.md).

Related chapters: [Prerequisites](01_getting_started/01_prerequisites.md),
[Installation](01_getting_started/02_installation.md),
[Architecture](02_concepts/01_architecture.md),
[Developer guide](03_developer/index.md),
[Networking](02_concepts/02_networking.md),
[VM templates](02_concepts/03_vm_templates.md),
[Controllers](02_concepts/04_controllers.md),
[Example cluster](02_concepts/05_example_cluster.md).