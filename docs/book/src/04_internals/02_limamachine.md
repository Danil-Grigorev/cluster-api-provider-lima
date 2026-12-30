# LimaMachine

Provisions and deletes the Lima instance backing a machine. Implements the [InfraMachine contract](https://cluster-api.sigs.k8s.io/developer/providers/contracts/infra-machine).

```mermaid
flowchart TD
    A["Wait owner Machine"] --> B["Wait infrastructureRef"]
    B --> C["Wait CP initialized, workers"]
    C --> D["Wait bootstrap secret"]
    D --> E["Wait template cached"]
    E --> F["Start instance"]
    F --> G["Poll status, wait addresses"]
    G --> H["providerID + addresses + Ready"]
    H --> I["Stamp workload Node"]
```

The finalizer `limamachine.infrastructure.cluster.x-k8s.io` guards deletion.

```mermaid
flowchart LR
    A["DeletionTimestamp"] --> B["Delete instance"]
    B --> C{"Gone?"}
    C -->|no| D["Requeue 5s"]
    C -->|yes| E["Drop finalizer"]
```

`spec.providerID` is `lima://<instance-name>`. Template resolution and resource overrides live in [VM templates](../02_concepts/03_vm_templates.md#from-template-to-instance).