# LimaVMTemplate

Pre-caches the template's base images on the host before any machine uses the template.

```mermaid
sequenceDiagram
    participant R as LimaVMTemplateReconciler
    participant L as LimaClient
    participant A as limactl-agent

    R->>R: skip if deleting/Ready
    R->>L: GetStatus(cache-name)
    L->>A: GET instance status
    A-->>L: operation state
    L->>A: POST prepare
```

The throwaway instance is named `<namespace>-<name>-cache`. The agent deletes it after downloading the base images without booting.

`paramMappings` resolve per machine at instance start. See [Param mappings](../02_concepts/03_vm_templates.md#param-mappings). A machine whose template is not `Ready` waits with reason `TemplateNotCached`. See [LimaMachine](02_limamachine.md).
