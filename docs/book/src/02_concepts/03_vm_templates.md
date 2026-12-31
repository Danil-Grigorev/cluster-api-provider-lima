# VM templates

CALI has three template CRDs.

- `LimaMachineTemplate` and `LimaClusterTemplate` follow the CAPI infrastructure contract templates ([infra-machine](https://cluster-api.sigs.k8s.io/developer/providers/contracts/infra-machine), [infra-cluster](https://cluster-api.sigs.k8s.io/developer/providers/contracts/infra-cluster)). They embed a `LimaMachineSpec` or `LimaClusterSpec` and are referenced from a [`ClusterClass`](https://cluster-api.sigs.k8s.io/reference/glossary#clusterclass) topology.
- `LimaVMTemplate` is CALI-specific: a declarative Lima instance template that is rendered, pre-cached, and substituted into real instances.

## LimaVMTemplate

`LimaVMTemplate.spec.template` is required and holds a `LimaTemplate`:

- `base`: template locators to extend. See [Base template locators](#base-template-locators).
- [`vmType`](https://lima-vm.io/docs/config/vmtype/): `qemu` or `vz`.
- `arch`, `cpus`, `memory`, `disk`.
- [`mounts`](https://lima-vm.io/docs/config/mount/): with 9p options.
- `mountInotify`.
- `provision`.
- `env`.
- `containerd`.
- `probes`.

Fields inside `template` are optional. Unset fields use Lima's defaults. Mounts require `location`. Other mount fields are optional.

## Base template locators

`base` entries are Lima template locators. CALI passes them to Lima. The controller pre-caches them through a throwaway instance, and `LimaMachine` renders the final YAML for `limactl start`.

```mermaid
flowchart LR
    BUILTIN[template:default] --> BASE[base]
    LOCAL[file] --> BASE
    REMOTE[URL] --> BASE
    GITHUB[github] --> BASE
    BASE --> CACHE[pre-cache]
    BASE --> RENDER[render]
    CACHE --> HOST[host cache]
    RENDER --> START[limactl start]
```

Supported locator forms:

| Form | Example | Docs |
|---|---|---|
| Built-in template | `template:fedora-45` | [Lima templates](https://lima-vm.io/docs/templates/) |
| Local file | `/path/to/t.yaml`, `file:///path/to/t.yaml` | Lima CLI help |
| Remote URL | `https://example.com/t.yaml` | Lima CLI help |
| GitHub repo | `github:lima-vm/lima/templates/fedora` | [GitHub template URLs](https://lima-vm.io/docs/templates/github/) |

> **Warning:** The `github:` scheme is experimental and requires Lima 2.0 or later.

Custom URL schemes can be added with `limactl-url-*` plugins ([URL handler plugins](https://lima-vm.io/docs/config/plugin/url/)).

## Param mappings

`spec.paramMappings` maps a Lima template param name to a path in a contract object. Resolved values become Lima template params. Any string in the rendered template can reference them with Lima's `{{ .Param.<name> }}` syntax.

Supported sources, identified by the part before the first dot:

- `cluster`: the owning `Cluster` object, for example `cluster.spec.topology.version`.
- `controlPlane`: the object from `spec.controlPlaneRef`, for example `controlPlane.spec.version`.

> **Note:** Missing paths are skipped. Empty strings stay unset. Non-string values return an error.

```yaml
paramMappings:
  kubernetesVersion: controlPlane.spec.version
```

The quickstart uses this mapping so the provisioning scripts install the Kubernetes minor version declared by the topology.

## Pre-caching the base images

The `LimaVMTemplate` controller caches base images on the host before any machine uses the template. See [LimaVMTemplate controller](../04_internals/01_limavmtemplate.md) for reconciliation and the `Ready` condition.

## From template to instance

When a `LimaMachine` is created, the provider resolves one instance configuration:

- `spec.templateRef` points at a `LimaVMTemplate`. The machine's `spec.image`, a template locator with default `default`, is the fallback when there is no reference. The two are mutually exclusive.
- The template's `paramMappings` are resolved against the cluster. Lima's marshaller renders the result into Lima YAML, preserving `vmType`, `arch`, probes, and other fields.
- Omitting `spec.resources` keeps the template values. Setting any field applies CRD defaults for the others (`memory` 4Gi, `disk` 10Gi), which override the template.
- Bootstrap data is packaged for the guest. Ignition is not supported.
- The machine's networks and guest DNS alias are added. See [Networking](02_networking.md).

```mermaid
flowchart LR
    subgraph VMTEMPLATE["LimaVMTemplate"]
        SPEC[spec.template]
        PARAMS[spec.paramMappings]
    end
    PARAMS --> RESOLVE[resolve]
    SPEC --> MARSHAL[render]
    RESOLVE --> MARSHAL
    MARSHAL --> START[limactl start]
```

## LimaMachineTemplate: capacity and node info

The controller derives the template's status from its spec and the referenced `LimaVMTemplate`.

- `status.capacity`: CPUs and memory, resolved in this order:
  1. `LimaMachineTemplate.spec.template.spec.resources`.
  2. `LimaVMTemplate.spec.template`.
  3. Host defaults: minimum of host CPUs and 4 CPUs, minimum of half host memory and 4 GiB.
- `status.nodeInfo`: architecture from `LimaVMTemplate.spec.template.arch` or the host architecture. Operating system is always `linux`.

CAPI uses these for topology-aware decisions. The actual instance gets its resources from the `LimaMachine` at creation time.

## Walkthrough: the quickstart examples

`examples/cluster.yaml` is a complete CAPI topology. The object-by-object walkthrough is in [Example cluster](04_example_cluster.md).
