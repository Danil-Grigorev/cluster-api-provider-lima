# Design: Ignition support

Status: proposal (revised). Scope: `api/v1alpha1`, `cloud/limactl`,
`controllers`, `cmd/limactl-agent` (guest scripts only).

Revision note: the first revision of this document routed Ignition
through Lima's cloud-init pipeline (cloud-final trigger,
`cloud-init clean --reboot`, and a merged cloud-config/seedfrom path).
That is withdrawn. Lima's cloud-init and Ignition are never mixed:
the guest image prepared from the VM template carries the Ignition
runtime the same way it carries kubeadm today, and the document is
applied by the image's own boot mechanism.

## 1. Background and current state

- Guests are provisioned through Lima's config drive. Everything the
  provider wants in the guest is baked into `cidata.iso` at instance
  creation: `StartRequest.Provision` entries flow
  `controllers/limamachine_controller.go` → adapter → limactl-agent →
  `yq` pipeline → `instance.Create`. Provisions are immutable once
  created.
- The VM template in use today (`examples/cluster.yaml`,
  `quick-start-vm`) is Ubuntu-based and installs kubeadm/kubelet
  through a `mode: system` provision. That provisioning run is how the
  node image gets prepared: by the time the instance is usable,
  kubeadm is in the image. Ignition should be prepared the same way.
- Bootstrap data today is cloud-config only. The seedfrom mechanism
  (`cloud/limactl/seedfrom.go`) writes the caller's cloud-config into
  the guest, merges it into a NoCloud seed, reboots once via
  `cloud-init clean --reboot`, and signals boot completion.
- `limactl.ValidateBootstrapFormat` **explicitly rejects** Ignition
  documents (`ignitionVersion` marker):
  `ignition bootstrap format is not supported; use format: cloud-config`.
- `LimaVMTemplate` (`api/v1alpha1/limavmtemplate_types.go`) is the
  declarative instance template referenced by `LimaMachine.spec.templateRef`.
  `LimaTemplate` mirrors upstream `limatype.LimaYAML`; Ignition is **not**
  a Lima field, so it must not go into the mirror.

Goal: let users express guest configuration as an Ignition document,
either on the VM template or as bootstrap data, and have the provider
apply it in the guest at first boot — with the Ignition runtime
prepared inside the image, and no entanglement with Lima's cloud-init.

## 2. Goals / non-goals

Goals:

- Accept Ignition v3.x config documents from two sources:
  `LimaVMTemplate.spec.ignition` (VM-level, declarative) and
  bootstrap data in Ignition format (machine-level).
- Prepare the Ignition runtime inside the guest image: the pinned
  `ignition` binary is installed through the template's system
  provisioning, exactly like kubeadm is today, so the image comes up
  Ignition-ready.
- Apply the document in the guest at first boot through an
  image-owned unit — no translation of the document into Lima
  provisions, and no mixing with Lima's cloud-init lifecycle (no
  cloud-final trigger, no `cloud-init clean --reboot`, no merge with
  the cloud-config seedfrom path).
- `Ready` condition semantics do not change: boot completion is
  signaled only after the document has been applied.
- No wire-protocol changes: `StartRequest.Provision` is generic enough.

Non-goals (v1):

- Butane input. Users compile Butane with the `butane` CLI; the provider
  accepts the resulting Ignition JSON/YAML only. (A future version may
  shell out to `butane` on the host if it is installed.)
- Disk/device reconfiguration semantics that require running in an
  initrd before the rootfs is mounted (FCOS-style `storage.filesystems`
  resize). Ignition running on a booted system supports files, systemd
  units/dropins, users, and networkd — see §6 caveats.
- Translating the Ignition document's semantics into Lima `provision`
  entries. Provisions only prepare the image and deliver the document;
  re-implementing Ignition semantics in the controller is out.
- Mixing the two bootstrap paths. An Ignition machine never runs the
  cloud-config seedfrom handoff, and a cloud-config machine never runs
  Ignition.
- Applying Ignition on every boot. Ignition is first-boot, one-shot;
  re-application is not supported (matches Lima's immutable config
  drive model).

## 3. API design

### 3.1 LimaVMTemplate: new `spec.ignition` field

The template CR keeps its current shape — Ubuntu-based, with the
kubeadm install provisions it carries today. `spec.ignition` only
selects the document; Ignition is not a Lima template key, so it is a
sibling of `spec.template`, not a field of the `LimaTemplate` mirror:

```go
// LimaVMTemplateSpec defines the declarative Lima template.
type LimaVMTemplateSpec struct {
	// Template is the declarative Lima instance template. ...
	Template LimaTemplate `json:"template"`

	// Ignition is the Ignition config applied to the guest at first
	// boot. Mutually exclusive with IgnitionFormat bootstrap data.
	// +optional
	Ignition *LimaIgnition `json:"ignition,omitempty"`
}

// LimaIgnition carries an Ignition config document.
type LimaIgnition struct {
	// Config is the Ignition config document inline (JSON or YAML,
	// Ignition v3.x). Mutually exclusive with ConfigRef.
	// +optional
	// +kubebuilder:validation:MaxLength=1536Ki
	Config *string `json:"config,omitempty"`

	// ConfigRef references a Secret or ConfigMap in the same namespace
	// whose "value" key holds the Ignition config document.
	// Mutually exclusive with Config.
	// +optional
	ConfigRef *corev1.LocalObjectReference `json:"configRef,omitempty"`
}
```

Rationale:

- Inline `Config` covers the common case (small documents) without a
  second object; `ConfigRef` keeps large documents (embedded file
  contents in `storage.files`) out of the CRD object and avoids
  etcd size pressure.
- `LocalObjectReference` (not `ObjectReference` like `templateRef`):
  the config is always namespace-local, same namespace as the template.
- CRD-level validation stays light: at most one of `config`/`configRef`
  is enforced in the controller (kubebuilder CEL would be nice but is
  not required for v1); document validity is checked at apply time by
  the `ignition` binary itself (§6).

### 3.2 LimaMachine: no new fields

`LimaMachine.spec` is unchanged. Ignition bootstrap data arrives
through the existing bootstrap data secret
(`machine.spec.bootstrap.dataSecretName`, key `value`). The only
behavior change is that `ValidateBootstrapFormat` stops rejecting it.

### 3.3 Source precedence and mutual exclusion

Exactly one Ignition source per machine:

1. `LimaVMTemplate.spec.ignition` (via `templateRef`), or
2. Ignition-format bootstrap data.

If both are present, `createInstance` fails with
`ReasonOperationFailed` and a message naming both sources.

Ignition and cloud-config bootstrap are mutually exclusive as well: if
the template carries Ignition and the bootstrap data is cloud-config,
`createInstance` fails the same way. The cloud-init path and the
Ignition path never run on the same machine. (The first revision
allowed this combination; it is withdrawn — it mixed the cloud-init
lifecycle with Ignition.)

## 4. Guest image preparation

The guest image is prepared from the VM template, exactly like the
Ubuntu template with kubeadm today. Nothing about the template CR's
shape changes. When an Ignition source is configured, the provider adds
the Ignition pieces to the instance's provisioning so the image comes
up ready:

1. **image preparation (`mode: system`)** — install the pinned
   Ignition binary (SHA-256-verified against the pinned `sha256sums`
   file) to `/usr/local/sbin/ignition`, and install the
   `lima-cai-ignition.service` oneshot unit. This is the same
   mechanism and the same lifecycle as the kubeadm install provision
   the template already carries.
2. **document delivery (`mode: data`)** — write the Ignition document
   to `/etc/lima-cai/ignition.json` (mode `0600`, owner `root:root`).

At boot, `lima-cai-ignition.service` runs the binary against the
document once, records state in `/etc/lima-cai/ignition.state`, and
gates the boot-completion signal: `/run/lima-boot-done` is written only
after the document has been applied, so `Ready` keeps its current
meaning. Failure leaves the machine `NotRunning`/`OperationFailed`
through the existing operation-error path.

No cloud-final trigger, no reboot handoff, no `cloud-init clean`, no
merge with the seedfrom path: Lima's cloud-init and Ignition stay
separate.

### 4.1 Where the ignition binary comes from

Decision for v1: **download a pinned release during image
preparation** (the template's provisioning run) with SHA-256
verification against the pinned `sha256sums` file — the same
provisioning lifecycle that installs kubeadm. The binary is ~13 MB;
embedding it base64 in every config drive would inflate the template
YAML by ~18 MB for machines that may not even use Ignition.

- Pinned version constant in `cloud/limactl/ignition.go`
  (e.g. `ignition.Version = "v3.2.0"`), URL derived from
  `https://github.com/coreos/ignition/releases/download/<ver>/ignition-<ver>-<arch>`.
- The download happens once, during provisioning — not at every boot;
  failures are reported like any other failed provision and the
  machine stays `NotRunning`/`OperationFailed` via the existing
  operation-error path.
- Alternative considered and rejected for v1: embedding the binary
  (offline environments); revisit if provisioning-time download proves
  flaky.

### 4.2 New package files

`cloud/limactl/ignition.go`:

```go
const ignitionVersion = "v3.2.0"

// IsIgnition reports whether data is an Ignition config document.
func IsIgnition(data string) bool { return strings.Contains(data, ignitionMarker) }

// BuildIgnitionProvisions packages the image-preparation and
// document-delivery provisions for an Ignition config.
func BuildIgnitionProvisions(config string) []Provision

// ValidateIgnition enforces that at most one Ignition source is set
// (template ignition vs ignition bootstrap data).
func ValidateIgnition(hasTemplateIgnition bool, bootstrapData string) error
```

The mutual-exclusion check stays in `cloud/limactl` (no API import);
the controller passes `vmTemplate.Spec.Ignition != nil`.

Scripts (`cloud/limactl/scripts/`):

- `install-ignition.sh` — the image-preparation script (pinned binary
  download, verification, unit install); same shape as the kubeadm
  install scripts the templates already use.
- `lima-cai-ignition.service` — the oneshot unit that applies the
  document and gates boot completion.

Removed from the first revision: `apply-ignition.sh` and
`ignition-trigger.sh` — they were the cloud-init mixing this revision
withdraws.

`ValidateBootstrapFormat` changes from reject to route: it keeps the
`ignitionVersion` marker detection but the controller decides the path
instead of erroring out.

## 5. Controller changes

All in `controllers/limamachine_controller.go`, inside `createInstance`:

### 5.1 Resolve the Ignition source

After `resolveTemplate`:

```go
ignitionConfig, err := r.resolveIgnitionConfig(ctx, vmTemplate) // secret/configmap read when ConfigRef is set
if err != nil { ...OperationFailed... }
if err := limactl.ValidateIgnition(vmTemplate.Spec.Ignition != nil, bootstrapData); err != nil { ... }
```

### 5.2 Choose the provision path

```go
switch {
case limactl.IsIgnition(bootstrapData):
	provisions = limactl.BuildIgnitionProvisions(bootstrapData) // replaces the seedfrom path
case vmTemplate.Spec.Ignition != nil:
	provisions = append(templateProvisions, limactl.BuildIgnitionProvisions(ignitionConfig)...)
default:
	provisions = limactl.BuildSeedfromProvisions(bootstrapData)
}
```

`StartRequest.Provision` carries the result; adapter and agent need no
changes — `Provision` is already a generic `[]Provision` baked through
the yq pipeline.

### 5.3 Conditions

No new condition types. Failures surface as `Ready=False` with
`OperationFailed` (missing template ref, both Ignition sources set,
Ignition combined with cloud-config bootstrap, `ConfigRef`
unresolvable, Ignition document empty). Guest-side apply failures
surface through the existing instance status/errors path.

## 6. Caveats and risks

- **Go-template hazard.** Lima renders provision `content` as a Go text
  template. Any `{{ ... }}` in an Ignition document (plausible inside
  `storage.files` contents) would be interpolated or eaten. The builder
  must reject documents containing `{{` / `}}` with a clear error, as
  the cloud-config path should too.
- **Booted-system semantics.** Ignition running after rootfs mount
  supports `storage.files`, `systemd`, `passwd/users`, `networkd`.
  Block-device and filesystem operations that expect pre-mount state
  are out of scope (§2); the apply unit does not attempt them.
- **Boot ordering.** The apply unit must run after document delivery
  and before the boot-completion signal; the unit is ordered
  accordingly. If the ordering proves fragile in testing, the v1
  fallback is to signal boot completion independently of the apply.
- **Immutability.** Provisions are baked into `cidata.iso` at creation;
  changing the Ignition source requires recreating the instance. This
  matches the existing model — `LimaMachine` spec is immutable after
  start.
- **Version pinning.** The guest Ignition binary version is pinned in
  the provider and installed during image preparation; documents must
  be valid for that version (v3.x). An invalid document fails apply,
  and the machine reports `OperationFailed` from the operation error
  path; the guest journal carries the `ignition` output.
- **Secret/ConfigMap size.** `ConfigRef` path has no kubebuilder size
  limit; the Secret/ConfigMap limits (~1 MiB) apply. Inline `Config`
  is capped at 1536 Ki by validation marker to stay under the CRD
  object limit headroom.

## 7. Examples

The template keeps the shape of the current Ubuntu template with
kubeadm installed (as in `examples/cluster.yaml`); `spec.ignition` is
the only addition:

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: LimaVMTemplate
metadata:
  name: worker
  namespace: default
spec:
  template:
    base: ["template:_images/ubuntu-lts"]
    vmType: vz
    cpus: 4
    memory: 8GiB
    # kubeadm/kubelet install provisions as in examples/cluster.yaml,
    # unchanged.
  ignition:
    configRef:
      name: worker-ignition
---
apiVersion: v1
kind: Secret
metadata:
  name: worker-ignition
  namespace: default
stringData:
  value: |
    {
      "ignitionVersion": 3,
      "systemd": {
        "units": [
          {"name": "motd.service", "enabled": true,
           "contents": "[Unit]\n[Service]\nType=oneshot\nExecStart=/bin/hostnamectl set-hostname worker\n[Install]"}
        ]
      }
    }
```

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: LimaMachine
metadata:
  name: worker-0
  namespace: default
spec:
  templateRef:
    kind: LimaVMTemplate
    name: worker
```

Ignition-format bootstrap data (with no template `ignition`) works the
same way through `machine.spec.bootstrap.dataSecretName`; the machine
must not also carry cloud-config bootstrap data (§3.3).

## 8. Implementation sketch (ordered)

1. `cloud/limactl/ignition.go` — `IsIgnition`, `BuildIgnitionProvisions`,
   `ValidateIgnition`; move `ignitionMarker` out of `seedfrom.go`.
2. `cloud/limactl/scripts/install-ignition.sh` and
   `lima-cai-ignition.service` (embed alongside existing scripts).
3. `ValidateBootstrapFormat`: drop the ignition rejection (or delete
   the function in favor of `IsIgnition` + `ValidateIgnition`).
4. `api/v1alpha1/limavmtemplate_types.go` — `Ignition` field + types;
   `make generate manifests`.
5. `controllers/limamachine_controller.go` — `resolveIgnitionConfig`,
   source selection in `createInstance`, mutual-exclusion checks
   (template vs bootstrap, Ignition vs cloud-config).
6. Unit tests: `ignition_test.go` (builder provisions, `{{` rejection,
   mutual exclusion), controller tests for the source paths.
7. `examples/cluster.yaml` update + e2e: template with kubeadm and
   inline Ignition setting a hostname, assert guest hostname after
   Ready.

## 9. Open questions

- Should the Ignition image-preparation provisions be appended by the
  provider (current proposal) or spelled out in the template by the
  author? Decide after the first e2e run.
- Should `ConfigRef` also accept `ObjectReference` for cross-namespace
  use? Leaning no (LocalObjectReference keeps RBAC simple).
- Boot-completion gating: whether the apply unit gates
  `/run/lima-boot-done` or boot completion is signaled independently
  (§6 boot ordering). Decide after the first e2e run.
- Offline/air-gapped guests: revisit embedded-binary delivery if the
  provisioning-time download is a real problem.