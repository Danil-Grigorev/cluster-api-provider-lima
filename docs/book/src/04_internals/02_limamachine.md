# LimaMachine

Provisions and deletes the Lima instance backing a machine. Implements the [InfraMachine contract](https://cluster-api.sigs.k8s.io/developer/providers/contracts/infra-machine).

## Provisioning

```mermaid
sequenceDiagram
    participant R as LimaMachineReconciler
    participant G as limactl-agent
    participant V as Lima instance

    R->>R: wait for owner
    R->>R: wait for CP
    R->>R: wait for bootstrap
    R->>R: wait for template
    R->>G: GET status
    G-->>R: absent
    R->>R: resolve template
    R->>G: POST start
    G-->>R: 202
    G->>V: limactl start
    R->>G: GET status
    G-->>R: running + IPs
    R->>R: set providerID/Ready
    R->>R: stamp workload Node
```

The finalizer `limamachine.infrastructure.cluster.x-k8s.io` guards deletion.

## Deletion

```mermaid
flowchart LR
    A[Deletion requested] --> B[delete instance]
    B --> C{"gone?"}
    C -->|no| D[requeue]
    C -->|yes| E[drop finalizer]
```

`spec.providerID` is `lima://<instance-name>`. Template resolution and resource overrides are in [VM templates: From template to instance](../02_concepts/03_vm_templates.md#from-template-to-instance).
