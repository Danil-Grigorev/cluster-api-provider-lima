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

The finalizer `limacluster.infrastructure.cluster.x-k8s.io` guards deletion.

```mermaid
flowchart LR
    A["DeletionTimestamp"] --> B["Remove DNS objects"]
    B --> C["Delete LB instance"]
    C --> D["Drop finalizer"]
```

The Service and EndpointSlice live in `cali-system`, owned by the `LimaCluster`. The rewrite rule patches the `coredns` ConfigMap. See [The load balancer VM](../02_concepts/02_networking.md#the-load-balancer-vm) and [In-cluster resolution](../02_concepts/02_networking.md#in-cluster-resolution-service-endpointslice-coredns-rewrite).