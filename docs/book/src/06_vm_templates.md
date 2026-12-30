# VM templates

[[_TOC_]]

CALI has three template CRDs, and they answer three different questions:

| CRD | Question | Location |
|---|---|---|
| `LimaVMTemplate` | What does a Lima guest look like? | `api/v1alpha1/limavmtemplate_types.go` |
| `LimaMachineTemplate` | What resources does a machine get? | `api/v1alpha1/limamachinetemplate_types.go` |
| `LimaClusterTemplate` | What infrastructure does the CAPI cluster get? | `api/v1alpha1/limaclustertemplate_types.go` |

`LimaMachineTemplate` and `LimaClusterTemplate` are ordinary CAPI
templates: they embed a `LimaMachineSpec` / `LimaClusterSpec` and are
referenced from a `ClusterClass` topology. `LimaVMTemplate` is the
distinctive one — a declarative Lima instance template that gets rendered,
pre-cached, and substituted into real instances.

## LimaVMTemplate

`LimaVMTemplate.spec.template` is a `LimaTemplate`, a Go mirror of Lima's
`limatype.LimaYAML` (`api/v1alpha1/limavmtemplate_types.go`): `base`
(template locators to extend), `vmType` (`qemu`/`vz` enum), `arch`,
`cpus`, `memory`, `disk`, `mounts` (with 9p options), `mountInotify`,
`provision`, `env`, `containerd`, and `probes`. Everything is optional
except `location` on a mount; unset fields fall through to Lima's own
defaults.

It also carries `spec.paramMappings`: a map from a Lima template param
name to a path in the cluster's contract objects, e.g.

```yaml
paramMappings:
  kubernetesVersion: controlPlane.spec.version
```

## Pre-caching the base images

`LimaVMTemplateReconciler` (`controllers/limavmtemplate_controller.go`)
makes the template's base images ready on the host before any machine
uses it:

1. It derives a throwaway instance name, `<namespace>-<name>-cache`.
2. It renders the declarative template to Lima YAML
   (`marshalLimaTemplate`) and calls `Lima.Prepare`.
3. The agent's `prepare` operation (`cmd/limactl-agent/main.go`):
   1. Creates the instance from the template.
   2. Runs Lima's `instance.Prepare`, which downloads the base images
      into the host-side cache.
   3. Deletes the instance without booting it.
4. The template's `Ready` condition reports the outcome:
   - Success: `True` with reason `Cached`.
   - In flight: `Preparing`.
   - Failure: `OperationFailed` (reasons in
     `api/v1alpha1/limavmtemplate_types.go`).

`LimaMachineReconciler` refuses to start machines whose referenced
template is not `Ready` yet, reporting `TemplateNotCached`
(`controllers/limamachine_controller.go`).

## From template to instance

When a `LimaMachine` is created, its reconciler resolves everything into
one `StartRequest`:

- `spec.templateRef` points at a `LimaVMTemplate`.
  - The machine's `spec.image` (a template locator, default `default`)
    is the fallback when there is no reference.
  - The two are mutually exclusive.
- `resolveTemplate` fetches the `LimaVMTemplate`, resolves its
  `paramMappings` against the cluster, and renders the result with
  `marshalLimaTemplate` into `StartRequest.TemplateYAML`.
- `spec.resources` (cpus/memory/disk) rides along as numeric overrides
  with Lima-template defaults (`quantityToGiB` converts to GiB; zero
  means "use the template default").
- Bootstrap data is packaged as `data` provisions (`BuildSeedfromProvisions`,
  `cloud/limactl/seedfrom.go`):
  - The cloud-config document is written to
    `/etc/lima-cai/user-cloud-config.yaml` alongside an apply script.
  - Ignition is rejected (`ValidateBootstrapFormat`).
- The guest DNS provision is appended (`limactl.DNSProvision()`).

`marshalLimaTemplate` (`controllers/limamachine_controller.go`) maps the
declarative fields one-to-one onto `limatype.LimaYAML` and serialises with
Lima's own `limayaml.Marshal` — so `vmType`, `arch`, probes and everything
else reach Lima unchanged, exactly as written in the CR.

On the agent side, `createInstance` (`cmd/limactl-agent/main.go`) applies
the remaining substitutions as yq expressions over the template before
`limactl start`:

- `.cpus`, `.memory`, `.disk` — from `StartRequest`, only when set.
- `.provision` — appended with the machine's provisions.
- `.networks` — set to the machine's network list (`user-v2`; see
  [Networking](05_networking.md)).
- `.hostResolver.hosts` — the guest DNS alias described in the
  networking chapter.

## Param substitution

`paramMappings` values are `<source>.<path>`, where the source is
`cluster` or `controlPlane` (`resolveTemplateParams`,
`controllers/limamachine_controller.go`). The `controlPlane` object is
fetched through the cluster's `spec.controlPlaneRef` — the contract object
named by the topology — and the path is read as a nested string.
Resolved values become Lima template params, so any string in the rendered
template can reference them with Lima's `{{ .Param.<name> }}` syntax. The
quickstart example wires `kubernetesVersion: controlPlane.spec.version`
so the provisioning scripts install the same Kubernetes minor version the
topology declares.

## LimaMachineTemplate: capacity and node info

`LimaMachineTemplateReconciler`
(`controllers/limamachinetemplate_controller.go`) derives the template's
status from its spec and the referenced `LimaVMTemplate`:

- `status.capacity`: cpus and memory, resolved in order:
  1. `LimaMachineTemplate.spec.template.spec.resources`
  2. `LimaVMTemplate.spec.template`
  3. Host defaults from the agent (`GET /v1/host`: min(host CPUs, 4),
     min(half host memory, 4 GiB)).
- `status.nodeInfo`: architecture from `LimaVMTemplate.spec.template.arch`
  or the host arch, operating system always `linux`.

CAPI uses these for topology-aware decisions; the actual instance still
gets its resources from the `LimaMachine` at creation time.

## Walkthrough: the quickstart examples

`examples/cluster.yaml` is a complete CAPI topology; the pieces connect
like this.

The `ClusterClass` wires the templates together:

```yaml
spec:
  controlPlane:
    templateRef:            # KubeadmControlPlaneTemplate
    machineInfrastructure:
      templateRef:          # LimaMachineTemplate quick-start-control-plane
  infrastructure:
    templateRef:            # LimaClusterTemplate quick-start
  workers:
    machineDeployments:
    - class: worker
      infrastructure:
        templateRef:        # LimaMachineTemplate quick-start-worker
```

The `LimaClusterTemplate` sets the load balancer's VM type:

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: LimaClusterTemplate
metadata:
  name: quick-start
spec:
  template:
    spec:
      vmType: qemu
```

The `LimaMachineTemplate`s pin the per-role sizing and reference the
shared `LimaVMTemplate`:

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: LimaMachineTemplate
metadata:
  name: quick-start-control-plane
spec:
  template:
    spec:
      templateRef:
        apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
        kind: LimaVMTemplate
        name: quick-start-vm
      resources:
        cpus: 2
        memory: 2Gi
        disk: 20Gi
```

The `LimaVMTemplate` carries the guest definition: `base` extends
`template:fedora-45`, `vmType: qemu`, `paramMappings` resolves
`kubernetesVersion` from the control plane, and the `provision` scripts
install kubelet/kubeadm and configure containerd. The scripts derive from
Lima's own `templates/k8s.yaml` with the standalone cluster setup removed —
CAPI's KubeadmConfig bootstrap provisions `kubeadm init/join` itself. The
`probes` section gates instance start on kubeadm being installed,
containerd running, and kubelet enabled, each with a hint pointing at
`/var/log/cloud-init-output.log`.

Two smaller examples round out the API surface:

- `examples/limavmtemplate.yaml` — a minimal guest template: extend
  `template:ubuntu-24.04`, `vmType: vz`, 4 CPUs, 8 GiB, and a writable
  mount of `~/.lima`.
- `examples/limamachine.yaml` — a bare `LimaMachine` with `image: default`
  and explicit resources, no `LimaVMTemplate` involved.