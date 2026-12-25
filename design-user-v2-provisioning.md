# Design: always provision on `user-v2`, via a post-kubeadm restart on qemu

## Current state

`controllers/limamachine_controller.go` picks the initial network per driver
in `networksFor`:

- `vz` → `user-v2` (rootless, no host setup).
- `qemu` → `shared` (managed, needs the privileged helper on the host).

At the tail of `Reconcile`, once the instance is running, the reconciler
stamps `spec.providerID`, sets addresses, marks the machine **Ready**, and
then stamps the workload cluster Node (`reconcileNode`). The network chosen
at creation is final for the life of the instance.

## Problem

`shared` is only acceptable for the early provisioning phase on qemu; the
end state for every machine should be `user-v2`. But switching networks at
creation time on qemu is not possible before the helper is guaranteed to be
set up, and we do not want to restart a VM in the middle of kubeadm, which
may still be pulling large images.

## Approach

Provisioning always ends on `user-v2`. Per driver:

- **vz**: unchanged — `user-v2` is attached from the very beginning by the
  controller (`networksFor` stays as it is).
- **qemu**: initially provisioned on `shared` (the machinery for this is
  already in place and `shared` carries provisioning traffic). Then, during
  machine reconcile — after `spec.providerID` is set and the providerID has
  been stamped on the workload cluster Node, but **before** the machine is
  marked Ready — the reconciler restarts the instance with the network
  config rewritten to `user-v2`.

The Node's existence is the trigger: it means kubeadm finished
successfully, so a restart no longer risks interrupting large downloads.

The switch is idempotent: it is needed exactly while a running qemu
instance's config still says `shared`.

## Changes

### 1. Wire contract: `cloud/limactl/api.go`

```go
// RestartRequest is the body of POST /v1/instances/{name}/restart.
type RestartRequest struct {
	// Networks replaces the instance's Lima network attachments.
	Networks []limatype.Network `json:"networks"`
}
```

### 2. Client interface: `cloud/limactl/limactl.go`

Add to `Client`:

```go
// Restart asynchronously rewrites the instance's networks and restarts it.
Restart(ctx context.Context, name string, req RestartRequest) error
```

### 3. Adapter: `cloud/limactl/adapter/adapter.go`

```go
// Restart issues a restart operation for the instance; ErrBusy if one
// is already in flight.
func (a *Adapter) Restart(ctx context.Context, name string, req limactl.RestartRequest) error {
	if err := a.do(ctx, http.MethodPost, "/v1/instances/"+name+"/restart", req, nil, http.StatusAccepted); err != nil {
		return fmt.Errorf("failed to restart lima instance %q: %w", name, err)
	}
	return nil
}
```

### 4. limactl-agent: `cmd/limactl-agent/main.go`

New endpoint, reusing the existing `launch` operation machinery (one op per
instance, `ErrBusy` on conflict) and the yq-expression style already used in
`createInstance`:

```go
mux.HandleFunc("POST /v1/instances/{name}/restart", a.restart)
```

```go
// restart rewrites the instance's networks in its config file and restarts it.
func (a *agent) restart(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var req limactl.RestartRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	//nolint:contextcheck // the operation is deliberately detached from the HTTP request context
	a.launch(w, name, "restart", func(ctx context.Context) error {
		inst, err := store.Inspect(ctx, name)
		if err != nil {
			return err
		}
		if err := writeNetworks(ctx, inst, req.Networks); err != nil {
			return err
		}
		return instance.Restart(ctx, inst, false)
	})
}

// writeNetworks applies the networks override to the instance's lima.yaml on disk.
func writeNetworks(ctx context.Context, inst *limatype.Instance, networks []limatype.Network) error {
	content, err := os.ReadFile(filepath.Join(inst.Dir, filenames.LimaYAML))
	if err != nil {
		return err
	}
	expr, err := json.Marshal(networks)
	if err != nil {
		return err
	}
	out, err := yqutil.EvaluateExpression(ctx, fmt.Sprintf(".networks = %s", expr), content)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(inst.Dir, filenames.LimaYAML), out, 0o644)
}
```

New imports: `github.com/lima-vm/lima/v2/pkg/limatype/filenames`.
`instance.Restart` (Lima's own package, already imported) stops the VM
gracefully, reconciles networks, and starts it again from the config on
disk.

### 5. `controllers/limaops.go`

Mirror the existing `Start` wrapper:

```go
// Restart asynchronously restarts the instance with new networks; busy
// restarts return limactl.ErrBusy.
func (l *LimaClient) Restart(ctx context.Context, name string, req limactl.RestartRequest) error {
	log := log.FromContext(ctx)
	err := l.client.Restart(ctx, name, req)
	if err != nil && errors.Is(err, limactl.ErrBusy) {
		log.Info("Lima instance is busy, requeuing", "instance", name, "retryAfter", busyRetryDelay)
		return limactl.ErrBusy
	}
	return err
}
```

### 6. Controller: `controllers/limamachine_controller.go`

`networksFor` is unchanged: initial provisioning still picks `user-v2` on
vz and `shared` on qemu.

`reconcileControlPlaneNode` returns `(ctrl.Result, error)`; completion of the
stamping is known from `err == nil` plus a zero check on the result: a zero
result means the Node is stamped, a requeue result means it is not yet. While
the control plane is not initialized yet it requeues instead of returning an
empty result:

```go
// reconcileControlPlaneNode stamps the workload cluster Node with the
// machine's providerID.
func (r *LimaMachineReconciler) reconcileControlPlaneNode(ctx context.Context, cluster *clusterv1.Cluster, limamachine *infrav1alpha1.LimaMachine) (ctrl.Result, error) {
	if !conditions.IsTrue(cluster, clusterv1.ClusterControlPlaneInitializedCondition) {
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}
	// ... unchanged: ClusterCache.GetClient, then reconcileNode
}
```

`reconcileNode` is unchanged: it returns an empty result when the Node
already carries the providerID or the patch just succeeded, and keeps
requeuing on the not-found path, so a zero `res` is exactly the "stamped"
signal.

The tail of `Reconcile` changes from:

```go
	providerID := fmt.Sprintf("lima://%s", name)
	limamachine.Spec.ProviderID = providerID
	limamachine.Status.Addresses = machineAddresses(st)
	setReadyCondition(limamachine, metav1.ConditionTrue, infrav1alpha1.ReasonRunning, "Lima instance is running")

	return r.reconcileControlPlaneNode(ctx, cluster, limamachine)
```

to:

```go
	providerID := fmt.Sprintf("lima://%s", name)
	limamachine.Spec.ProviderID = providerID
	limamachine.Status.Addresses = machineAddresses(st)

	// The stamped Node proves kubeadm finished; only then is a restart cheap.
	res, err := r.reconcileControlPlaneNode(ctx, cluster, limamachine)
	if err != nil || !res.IsZero() {
		return res, err
	}

	if needsUserV2Switch(st.Instance) {
		if err := r.Lima.Restart(ctx, name, limactl.RestartRequest{
			Networks: []limatype.Network{{Lima: userV2NetworkName}},
		}); err != nil {
			if errors.Is(err, limactl.ErrBusy) {
				return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
			}
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}

	setReadyCondition(limamachine, metav1.ConditionTrue, infrav1alpha1.ReasonRunning, "Lima instance is running")
	return ctrl.Result{}, nil
```

with the switch predicate, which decides solely on the `user-v2` network's
presence in the running instance's config:

```go
// needsUserV2Switch reports whether a running instance is still on the
// initial shared network and must be restarted onto user-v2.
func needsUserV2Switch(inst *limatype.Instance) bool {
	inst = cmp.Or(inst, new(limatype.Instance))
	return !slices.Contains(inst.Config.Networks, limatype.Network{Lima: userV2NetworkName})
}
```

`st.Instance` already carries `Config` from `store.Inspect` via the agent's
`GET /v1/instances/{name}`, so no status changes are needed.

## Resulting flow

1. Instance is created (vz: `user-v2`; qemu: `shared`) and boots; kubeadm
   runs to completion on the initial network.
2. Reconcile sees a running instance, sets `spec.providerID`, stamps the
   workload Node.
3. On qemu, the instance config is rewritten to `user-v2` and the VM is
   restarted; reconcile requeues while the operation is in flight or the
   instance is briefly not running.
4. Once the running instance's config shows `user-v2` (or it never needed
   a switch, i.e. vz), the machine is marked Ready. `Status.Addresses`
   picks up the `user-v2` IPs on the next pass via `machineAddresses`.

## Notes

- **Idempotency**: the predicate is derived from live instance state, so
  controller restarts and repeated reconciles neither re-issue nor skip the
  switch incorrectly.
- **Busy handling**: the agent serializes operations per instance; an
  in-flight restart surfaces as `ErrBusy` and requeues, exactly like start
  and delete today.
- **Out of scope**: `limacluster_controller.go`'s `hostAccessNetwork` still
  maps qemu to `shared`; it should be revisited once all machines land on
  `user-v2`, and a restart that fails partway (instance left stopped) is
  handled by the existing not-running requeue path, not by new code here.