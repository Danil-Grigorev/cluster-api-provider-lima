# Example cluster

[[_TOC_]]

`examples/cluster.yaml` is a complete CAPI topology on CALI: one control
plane and one worker, each a Lima VM, with kindnet as the CNI. The file
applies as-is to any management cluster with CALI installed. The `make e2e`
dev-loop test provisions exactly this file, scales it and deletes it
([test/e2e/e2e_test.go](https://github.com/Danil-Grigorev/cluster-api-provider-lima/blob/main/test/e2e/e2e_test.go)).

The file holds ten objects: a `ClusterClass`, a `Cluster`, a
`LimaClusterTemplate`, a `LimaVMTemplate`, a `KubeadmControlPlaneTemplate`,
two `LimaMachineTemplate`s, a `KubeadmConfigTemplate`, a
`ClusterResourceSet` and its ConfigMap.

## ClusterClass: wiring the templates

`ClusterClass quick-start` names one template per role:

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata:
  name: quick-start
  namespace: default
spec:
  controlPlane:
    templateRef:
      apiVersion: controlplane.cluster.x-k8s.io/v1beta2
      kind: KubeadmControlPlaneTemplate
      name: quick-start-control-plane
    machineInfrastructure:
      templateRef:
        apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
        kind: LimaMachineTemplate
        name: quick-start-control-plane
  infrastructure:
    templateRef:
      apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
      kind: LimaClusterTemplate
      name: quick-start
  workers:
    machineDeployments:
    - class: worker
      bootstrap:
        templateRef:
          apiVersion: bootstrap.cluster.x-k8s.io/v1beta2
          kind: KubeadmConfigTemplate
          name: quick-start-worker
      infrastructure:
        templateRef:
          apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
          kind: LimaMachineTemplate
          name: quick-start-worker
```

## Cluster: topology and CIDRs

`Cluster quick-start` selects the class and fixes the sizing:

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: quick-start
  namespace: default
  labels:
    cni: quick-start-crs-0
spec:
  clusterNetwork:
    pods:
      cidrBlocks:
      - 10.244.0.0/16
    services:
      cidrBlocks:
      - 10.128.0.0/12
  topology:
    classRef:
      name: quick-start
    version: v1.37.4
    controlPlane:
      replicas: 1
    workers:
      machineDeployments:
      - class: worker
        name: md-0
        replicas: 1
```

- Pod CIDR `10.244.0.0/16`, service CIDR `10.128.0.0/12`; kindnet's
  `POD_SUBNET` matches the pod CIDR.
- The `cni: quick-start-crs-0` label selects this cluster for the
  [ClusterResourceSet](#clusterresourceset-cni-via-configmap) below.
- Kubernetes version `v1.37.4`; the guest templates resolve it through
  [param substitution](06_vm_templates.md#param-substitution).

## LimaClusterTemplate: load balancer defaults

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: LimaClusterTemplate
metadata:
  name: quick-start
  namespace: default
spec:
  template:
    spec: {}
```

The spec is empty: `LimaClusterSpec.vmType` is optional, unset means the
host default VM type, and the load balancer VM gets Lima's defaults. The
reconciler still creates the `<namespace>-<cluster>-lb` HAProxy VM and
publishes the control plane endpoint; see
[Networking](05_networking.md#the-load-balancer-vm).

## LimaVMTemplate: the guest definition

Excerpt; the full scripts live in `examples/cluster.yaml`:

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: LimaVMTemplate
metadata:
  name: quick-start-vm
  namespace: default
spec:
  paramMappings:
    # Resolved from the contract object pointed at by the cluster's controlPlaneRef.
    kubernetesVersion: controlPlane.spec.version
  template:
    base:
    - template:fedora-45
    containerd:
      system: true
      user: false
    provision:
    # Node prerequisites + kubelet/kubeadm install.
    - mode: system
      script: |
        ...
```

Facts the excerpt leaves out:

- `base` extends `template:fedora-45`; no `vmType` is set, so instances
  use the host default.
- `paramMappings` resolves `kubernetesVersion` from the control-plane
  contract object; the provisioning script trims it to the minor version
  (`v1.37.4` → `v1.37`) because the pkgs.k8s.io repos are keyed by minor
  version only.
- The first provision script loads the kernel modules, sets the sysctls,
  disables swap (Fedora enables zram by default), installs kubelet and
  kubeadm from the pkgs.k8s.io rpm repo, and enables kubelet without
  starting it.
- The second script writes the containerd drop-in at
  `/etc/containerd/conf.d/k8s.toml`: systemd cgroup driver, sandbox image
  taken from `kubeadm config images list`, then restarts containerd.
- Both scripts derive from Lima's `templates/k8s.yaml` with the
  standalone cluster setup removed; the CAPI KubeadmConfig bootstrap
  provisions `kubeadm init/join` itself.
- The `probes` section gates instance start on kubeadm installed,
  containerd running, and kubelet enabled; each probe's hint points at
  `/var/log/cloud-init-output.log` in the guest.

## KubeadmControlPlaneTemplate: control-plane bootstrap

```yaml
apiVersion: controlplane.cluster.x-k8s.io/v1beta2
kind: KubeadmControlPlaneTemplate
metadata:
  name: quick-start-control-plane
  namespace: default
spec:
  template:
    spec:
      kubeadmConfigSpec:
        initConfiguration:
          nodeRegistration:
            kubeletExtraArgs:
            - name: node-labels
              value: ingress-ready=true
        preKubeadmCommands:
        - echo "Hello, from Lima!"
```

The node label marks control-plane nodes ingress-ready; the
pre-kubeadm command is a smoke-test print.

## LimaMachineTemplate: per-role sizing

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: LimaMachineTemplate
metadata:
  name: quick-start-control-plane
  namespace: default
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

- Control plane: 2 CPUs, 2Gi memory, 20Gi disk.
- Worker (`quick-start-worker`): 1 CPU, 1Gi memory, 10Gi disk.
- Both reference the shared `LimaVMTemplate quick-start-vm` through
  `templateRef`.

## KubeadmConfigTemplate: worker bootstrap

```yaml
apiVersion: bootstrap.cluster.x-k8s.io/v1beta2
kind: KubeadmConfigTemplate
metadata:
  name: quick-start-worker
  namespace: default
spec:
  template:
    spec:
      format: cloud-config
```

The single field is `format: cloud-config`; CAPI fills in the join
configuration.

## ClusterResourceSet: CNI via ConfigMap

```yaml
# CAPD-style ClusterResourceSet: applies the CNI resources below to every
# Cluster labeled cni=quick-start-crs-0. Strategy ApplyOnce applies them
# once per cluster.
apiVersion: addons.cluster.x-k8s.io/v1beta2
kind: ClusterResourceSet
metadata:
  name: quick-start-crs-0
  namespace: default
spec:
  strategy: ApplyOnce
  clusterSelector:
    matchLabels:
      cni: quick-start-crs-0
  resources:
    - name: cni-quick-start-crs-0
      kind: ConfigMap
```

The ConfigMap carries `kindnet.yaml`: the kindnet DaemonSet, its
ServiceAccount, ClusterRole and ClusterRoleBinding. kindnet's `POD_SUBNET`
is `10.244.0.0/16`, matching the Cluster's pod CIDR.

## Apply and verify

Requirements: a management cluster with CALI installed
([Installation](03_installation.md)). The file applies CRs only; the CRDs
come from the CAPI operator and the provider bundle.

```sh
kubectl apply -f examples/cluster.yaml
```

Instances get names prefixed with the namespace: `default-quick-start-*`
plus `default-quick-start-lb` for the load balancer. Watch the cluster
reach `Provisioned`:

```sh
kubectl get cluster,limamachine,limaclustertemplate,lvmtemplate
```

The `make e2e` test asserts the full lifecycle of this file: the
`Provisioned` phase, the control plane endpoint published on port 6443,
all machines ready, the workload API reachable from the host over the
`.local` endpoint, worker scaling 1 → 2 → 1 and control plane scaling
1 → 3 → 1, and deletion leaving the host clean
([test/e2e/e2e_test.go](https://github.com/Danil-Grigorev/cluster-api-provider-lima/blob/main/test/e2e/e2e_test.go)).

## Other examples

- `examples/limavmtemplate.yaml`: a minimal guest template: base
  `template:ubuntu-24.04`, `vmType: vz`, 4 CPUs, 8 GiB memory, and a
  writable mount of `~/.lima`.
- `examples/limamachine.yaml`: a bare `LimaMachine` with `image: default`
  and explicit resources (2 CPUs, 4Gi memory, 10Gi disk); no
  `LimaVMTemplate` involved.

Related: [VM templates](06_vm_templates.md),
[Networking](05_networking.md),
[Developer guide](04_developer.md).