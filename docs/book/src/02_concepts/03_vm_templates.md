# VM templates

CALI has three template CRDs, and they answer three different questions:

| CRD | Question | Location |
|---|---|---|
| `LimaVMTemplate` | What does a Lima guest look like? | `api/v1alpha1/limavmtemplate_types.go` |
| `LimaMachineTemplate` | What resources does a machine get? | `api/v1alpha1/limamachinetemplate_types.go` |
| `LimaClusterTemplate` | What infrastructure does the CAPI cluster get? | `api/v1alpha1/limaclustertemplate_types.go` |

`LimaMachineTemplate` and `LimaClusterTemplate` are ordinary CAPI
templates: they embed a `LimaMachineSpec` / `LimaClusterSpec` and are
referenced from a [`ClusterClass`](https://cluster-api.sigs.k8s.io/reference/glossary#clusterclass) topology. `LimaVMTemplate` is the
distinctive one: a declarative Lima instance template that gets rendered,
pre-cached, and substituted into real instances.

## LimaVMTemplate

`LimaVMTemplate.spec.template` is a `LimaTemplate`:

- `base`: template locators to extend (see [Base template locators](#base-template-locators))
- [`vmType`](https://lima-vm.io/docs/config/vmtype/): `qemu`/`vz` enum
- `arch`, `cpus`, `memory`, `disk`
- [`mounts`](https://lima-vm.io/docs/config/mount/): with 9p options
- `mountInotify`
- `provision`
- `env`
- `containerd`
- `probes`

Everything is optional except `location` on a mount. Unset fields fall through to Lima's own defaults.

## Base template locators

`base` entries are Lima template locators. CALI passes them through to Lima unchanged. The `LimaVMTemplate` controller pre-caches them on the host through a throwaway instance, and `LimaMachine` renders the final YAML for `limactl start`.

```mermaid
flowchart LR
    BUILTIN["template:default"] --> BASE
    LOCAL["local file / file://"] --> BASE
    REMOTE["https:// URL"] --> BASE
    GITHUB["github: repo path"] --> BASE
    BASE["LimaVMTemplate.spec.template.base"] --> CACHE["LimaVMTemplate controller<br/>pre-cache"]
    BASE --> RENDER["LimaMachine controller<br/>render Lima YAML"]
    CACHE --> HOST["host base image cache"]
    RENDER --> START["limactl start"]
```

Supported locator forms:

| Form | Example | Docs |
|---|---|---|
| Built-in template | `template:fedora-45` | [Lima templates](https://lima-vm.io/docs/templates/) |
| Local file | `/path/to/t.yaml`, `file:///path/to/t.yaml` | Lima CLI help, no dedicated page |
| Remote URL | `https://example.com/t.yaml` | Lima CLI help, no dedicated page |
| GitHub repo | `github:lima-vm/lima/templates/fedora` | [GitHub template URLs](https://lima-vm.io/docs/templates/github/) |

The `github:` scheme is experimental and requires Lima >= 2.0. Custom URL schemes can be added with `limactl-url-*` plugins ([URL handler plugins](https://lima-vm.io/docs/config/plugin/url/)).

## Param mappings

`spec.paramMappings` maps a Lima template param name to a path in a contract object. Resolved values become Lima template params. Any string in the rendered template can reference them with Lima's `{{ .Param.<name> }}` syntax.

Supported sources (the part before the first dot):

- `cluster`: the owning `Cluster` object, e.g. `cluster.spec.topology`
- `controlPlane`: the control plane object from `spec.controlPlaneRef`, e.g. `controlPlane.spec.version`

Unresolvable paths are skipped silently. Empty values stay unset.

```yaml
paramMappings:
  kubernetesVersion: controlPlane.spec.version
```

The quickstart example wires `kubernetesVersion: controlPlane.spec.version` so the provisioning scripts install the same Kubernetes minor version the topology declares.

## Pre-caching the base images

The `LimaVMTemplate` controller makes the template's base images ready
on the host before any machine uses it. It caches them through a
throwaway instance that is deleted without booting, and reports the
outcome in the template's `Ready` condition:

- Success: `True` with reason `Cached`.
- In flight: `Preparing`.
- Failure: `OperationFailed`.

Machines whose referenced template is not `Ready` yet refuse to start,
reporting `TemplateNotCached`.

## From template to instance

When a `LimaMachine` is created, the provider resolves everything into
one instance configuration:

- `spec.templateRef` points at a `LimaVMTemplate`. The machine's
  `spec.image` (a template locator, default `default`) is the fallback
  when there is no reference. The two are mutually exclusive.
- The template's `paramMappings` are resolved against the cluster, and
  the result is rendered into Lima YAML with Lima's own marshaller, so
  `vmType`, `arch`, probes and everything else reach Lima unchanged,
  exactly as written in the CR.
- `spec.resources` (cpus/memory/disk) override the rendered values.
  Unset fields keep the template or Lima defaults.
- Bootstrap data is packaged for the guest. Ignition is not supported.
- The machine's networks and the guest DNS alias are added (see
  [Networking](02_networking.md)).

```mermaid
flowchart LR
    subgraph VMTEMPLATE["LimaVMTemplate"]
        SPEC["spec.template"]
        PARAMS["spec.paramMappings"]
    end
    PARAMS --> RESOLVE["resolve params against<br/>cluster / controlPlane"]
    SPEC --> MARSHAL["render Lima YAML"]
    RESOLVE --> MARSHAL
    MARSHAL --> START["limactl start"]
```

## LimaMachineTemplate: capacity and node info

The controller derives the template's status from its spec and the
referenced `LimaVMTemplate`:

- `status.capacity`: cpus and memory, resolved in order:
  1. `LimaMachineTemplate.spec.template.spec.resources`
  2. `LimaVMTemplate.spec.template`
  3. Host defaults: min(host CPUs, 4) CPUs, min(half host memory, 4 GiB).
- `status.nodeInfo`: architecture from `LimaVMTemplate.spec.template.arch`
  or the host arch, operating system always `linux`.

CAPI uses these for topology-aware decisions. The actual instance still
gets its resources from the `LimaMachine` at creation time.

## Walkthrough: the quickstart examples

`examples/cluster.yaml` is a complete CAPI topology. The object-by-object
walkthrough is in [example cluster](04_example_cluster.md).

Related: [Networking](02_networking.md),
[Example cluster](04_example_cluster.md),
[Installation](../01_getting_started/02_installation.md).