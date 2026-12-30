# LimaCluster

Provisions the cluster's load balancer VM and publishes the control plane endpoint. Honors the CAPI pause condition.

```mermaid
flowchart TD
    A["Control plane machines"] --> B["HAProxy config"]
    B --> C["WriteLBConfig"]
    C --> D{"LB instance"}
    D -->|absent| E["Start LB"]
    D -->|running| F["Wait network addresses"]
    F --> G["loadBalancerAddress"]
    G --> H["Service + EndpointSlice"]
    H --> I["CoreDNS rewrite"]
    I --> J["Publish endpoint :6443"]
```

The finalizer `limacluster.infrastructure.cluster.x-k8s.io` guards deletion. The Service and EndpointSlice carry controller owner references, so garbage collection would cascade their removal, yet `reconcileDelete` still deletes them explicitly before touching the LB instance. The CoreDNS rewrite rule stays in the ConfigMap after deletion. Without the cluster label, deletion drops the finalizer immediately.

```mermaid
flowchart LR
    A["DeletionTimestamp"] --> B["Delete Service + EndpointSlice"]
    B --> C["Delete LB instance"]
    C --> D{"Instance gone?"}
    D -->|no| C
    D -->|yes| E["Drop finalizer"]
```

The Service and EndpointSlice live in `cali-system`, owned by the `LimaCluster`. The rewrite rule patches the `coredns` ConfigMap. See [The load balancer VM](../02_concepts/02_networking.md#the-load-balancer-vm) and [In-cluster resolution](../02_concepts/02_networking.md#in-cluster-resolution-service-endpointslice-coredns-rewrite).