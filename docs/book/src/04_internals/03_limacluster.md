# LimaCluster

Provisions the cluster's load balancer VM and publishes the control plane endpoint. Honors the CAPI pause condition.

## Provisioning

```mermaid
flowchart TD
    A[control-plane machines] --> B[HAProxy config]
    B --> C[write config]
    C --> D{"LB instance"}
    D -->|absent| E[start LB]
    D -->|running| F[wait addresses]
    F --> G[publish address]
    G --> H[DNS objects]
    H --> I[CoreDNS rewrite]
    I --> J[endpoint :6443]
```

The finalizer `limacluster.infrastructure.cluster.x-k8s.io` guards deletion of the LB instance. `reconcileDelete` deletes the Service and EndpointSlice before deleting the LB instance. Without the cluster label, deletion drops the finalizer immediately.

> **Note:** The CoreDNS rewrite rule stays in the ConfigMap after the `LimaCluster` is deleted.

## Deletion

```mermaid
flowchart LR
    A[Deletion requested] --> B[delete DNS objects]
    B --> C[delete LB instance]
    C --> D{"gone?"}
    D -->|no| C
    D -->|yes| E[drop finalizer]
```

The Service and EndpointSlice live in `cali-system`. The rewrite rule patches `kube-system/coredns`. See [Networking: The load balancer VM](../02_concepts/02_networking.md#the-load-balancer-vm) and [In-cluster resolution](../02_concepts/02_networking.md#in-cluster-resolution-service-endpointslice-coredns-rewrite).
