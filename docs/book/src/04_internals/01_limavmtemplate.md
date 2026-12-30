# LimaVMTemplate

Pre-caches the template's base images on the host before any machine uses the template. CALI-specific, no CAPI counterpart.

```mermaid
flowchart TD
    A["Reconcile"] --> B{"Ready?"}
    B -->|yes| C["Skip"]
    B -->|no| D["GetStatus cache instance"]
    D --> E{"Operation"}
    E -->|busy| F["Preparing, requeue 5s"]
    E -->|failed| G["OperationFailed, reissue"]
    E -->|cached| H["Ready=True Cached"]
    E -->|absent| I["Prepare instance"]
```

The throwaway instance is named `<namespace>-<name>-cache`. The agent builds it from the template, downloads the base images, then deletes it without booting.

No finalizer. Deleting a template is a no-op.

`paramMappings` resolve per machine at instance start. See [Param mappings](../02_concepts/03_vm_templates.md#param-mappings). A machine whose template is not `Ready` waits with reason `TemplateNotCached`. See [LimaMachine](02_limamachine.md).