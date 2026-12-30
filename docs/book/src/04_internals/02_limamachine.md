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

The provisioning chain across components:

```mermaid
sequenceDiagram
    participant R as LimaMachineReconciler
    participant C as LimaClient
    participant A as Adapter
    participant G as limactl-agent
    participant S as Lima store

    R->>C: Status(name)
    C->>A: GetStatus(name)
    A->>G: GET /v1/instances/{name}
    G->>S: store.Inspect
    S-->>G: ErrNotExist
    G-->>A: 200, no instance
    A-->>C: ok
    C-->>R: absent
    R->>R: resolveTemplate
    R->>C: Start(name, req)
    C->>A: Start(name, req)
    A->>G: POST /v1/instances/{name}/start
    G-->>A: 202
    A-->>C: ok
    C-->>R: ok
    Note over G,S: createInstance, then limactl start (async)
    R->>C: Status(name), requeue 5s
    C->>A: GetStatus(name)
    A->>G: GET /v1/instances/{name}
    G->>S: store.Inspect
    S-->>G: Running
    G-->>A: status + IPs
    A-->>C: status
    C-->>R: running
    R->>R: providerID, Ready=True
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