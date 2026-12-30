# LimaVMTemplate

Pre-caches the template's base images on the host before any machine uses the template. CALI-specific, no CAPI counterpart.

```mermaid
sequenceDiagram
    participant R as LimaVMTemplateReconciler
    participant L as LimaClient
    participant A as limactl-agent

    R->>R: skip if deleting or Ready
    R->>L: GetStatus(<ns>-<name>-cache)
    L->>A: GET instance status
    A-->>L: operation state
    alt busy
        R->>R: Ready=False Preparing
        R->>R: requeue 5s
    else failed
        R->>R: Ready=False OperationFailed
        R->>R: reissue Prepare
    else cached
        R->>R: Ready=True Cached
    else absent
        R->>R: render template YAML
        R->>L: Prepare(name, YAML)
        L->>A: POST prepare
        R->>R: Ready=False Preparing
        R->>R: requeue 5s
    end
    R->>R: patch Ready condition
```

The throwaway instance is named `<namespace>-<name>-cache`. The agent builds it from the template, downloads the base images, then deletes it without booting.

Deleting a template is a no-op.

`paramMappings` resolve per machine at instance start. See [Param mappings](../02_concepts/03_vm_templates.md#param-mappings). A machine whose template is not `Ready` waits with reason `TemplateNotCached`. See [LimaMachine](02_limamachine.md).