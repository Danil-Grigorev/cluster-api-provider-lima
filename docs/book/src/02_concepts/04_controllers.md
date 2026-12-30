# Controllers

The manager runs one reconciler per infrastructure CRD. Each one drives Lima through the contract in [Architecture](01_architecture.md#the-contract).

```mermaid
flowchart LR
    LVT["LimaVMTemplate"] --> CACHE["cache instance"]
    LM["LimaMachine"] --> VM["Lima instance"]
    LC["LimaCluster"] --> LB["LB VM"]
```

A fourth reconciler derives status for `LimaMachineTemplate`. See [VM templates](03_vm_templates.md#limamachinetemplate-capacity-and-node-info).

## LimaVMTemplate

Pre-caches the template's base images on the host before any machine uses the template. CALI-specific, no CAPI counterpart.

The reconciler derives a throwaway instance name from the template, `<namespace>-<name>-cache`, sanitized like every other instance name. It asks the agent to prepare that instance. The agent creates the instance from the template, downloads its base images, then deletes it without booting. The reconciler polls the operation and requeues every 5 seconds while it runs.

The `Ready` condition reports the outcome:

- `True`, reason `Cached`. The base images are on the host.
- `False`, reason `Preparing`. An operation is in flight.
- `False`, reason `OperationFailed`. The last attempt failed. The controller re-issues the prepare.

No finalizer. Deleting a template is a no-op, the cache instance is transient and already gone.

Pre-cache renders the template as declared. `paramMappings` resolve per machine when the instance starts (see [VM templates → Param mappings](03_vm_templates.md#param-mappings)). A machine whose template is not `Ready` waits and reports `TemplateNotCached`.

## LimaMachine

Provisions and deletes the Lima instance backing a machine. It follows the standard [CAPI Machine lifecycle](https://cluster-api.sigs.k8s.io/developer/core/controllers/machine) and implements the [InfraMachine contract](https://cluster-api.sigs.k8s.io/developer/providers/contracts/infra-machine).

Provisioning waits for the owner `Machine`, the cluster `infrastructureRef`, control plane initialization for worker machines, and the bootstrap data secret. It then resolves the template and starts the instance. The request flow is drawn in [Architecture](01_architecture.md#request-flow-machine-provisioning). Template resolution and resource overrides live in [VM templates](03_vm_templates.md#from-template-to-instance).

Once the instance runs:

- `spec.providerID` is set to `lima://<instance-name>`.
- `status.addresses` reports the instance's network addresses.
- `Ready` turns `True`, reason `Running`, and `status.initialization.provisioned` is set.
- The workload cluster `Node` is stamped with the providerID once the control plane is initialized.

The finalizer `limamachine.infrastructure.cluster.x-k8s.io` guards deletion. The reconciler deletes the instance and drops the finalizer only after the instance is gone from the host.

The reconciler watches owner `Machine` objects, `LimaCluster`, `Cluster`, and `LimaVMTemplate` through a `spec.templateRef` field index.

## LimaCluster

Provisions the cluster's load balancer VM and publishes the control plane endpoint. It follows the [CAPI Cluster lifecycle](https://cluster-api.sigs.k8s.io/developer/core/controllers/cluster).

- Renders an HAProxy config from the control plane machines' internal addresses.
- Creates the LB instance and waits for an address on each of its networks.
- Publishes `spec.controlPlaneEndpoint` as the LB's mDNS hostname on port 6443 and records `status.loadBalancerAddress`.
- Keeps the in-cluster DNS objects in sync: a headless Service, an EndpointSlice, and a CoreDNS rewrite rule, all owned by the `LimaCluster`.
- Honors the CAPI pause condition.

The finalizer `limacluster.infrastructure.cluster.x-k8s.io` guards deletion. It removes the DNS objects and the LB instance before dropping it. The load balancer itself is explained in [Networking → The load balancer VM](02_networking.md#the-load-balancer-vm).

Related: [Architecture](01_architecture.md),
[Networking](02_networking.md),
[VM templates](03_vm_templates.md),
[Example cluster](05_example_cluster.md).