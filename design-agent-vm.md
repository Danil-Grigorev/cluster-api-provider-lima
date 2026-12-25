# Design: run limactl-agent inside a dedicated VM

Status: draft. Scope: `cmd/limactl-agent`, host bootstrap, controller wiring.

## Problem

`limactl-agent` is the host-side entry point the in-cluster controller talks
to. Running it as a bare host process has three weaknesses:

- **Lifecycle.** It is an unmanaged process: it dies on reboot/logout and
  nothing guarantees a single, reproducible instance.
- **Identity.** The controller needs a stable address to reach the agent,
  which today means maintaining host `/etc/hosts` entries — entries the
  in-cluster controller cannot write and that drift as VMs come and go.
- **Footprint.** There is no clean boundary around "the thing that controls
  the host"; it is just a process on the host.

## Goal

Move `limactl-agent` into a dedicated, self-managing VM — *the agent VM* — so
that it is a singleton with a stable identity and a clean teardown, and so
that the host carries exactly one piece of state we control.

## Non-goals

- No HA / multiple agent replicas.
- No change to the controller-facing HTTP API; the controller talks to the
  agent exactly as today.
- No change to how Lima instances are managed; only *where* the agent lives.

## Design

### Components

1. **`lima-ctl-agent`** — a `limactl` plugin.
   `lima-ctl-agent start` creates and starts the agent VM from a published
   template and provisions the single host-side `/etc/hosts` entry.

2. **Agent VM** — a Lima VM running `limactl-agent` as a service.
   - Attached to `user-v2` (VM↔VM reachability to every cluster VM, no host
     setup needed).
   - Attached to `shared` (reachable from the host and from kind).
   - Static IP, so its address never changes.
   - Auto-starts on host boot; exactly one instance exists.

3. **`limactl-agent` (inside the VM)** — controller-facing HTTP API unchanged.
   Lima itself is only installed on the host, so to manage instances the agent
   shells out to `limactl` on the host over SSH (Lima's guest→host path). It
   never manages anything "inside" the agent VM.

4. **Host `/etc/hosts`** — exactly one entry:
   `<static-ip> <agent-hostname>`. Written once at bootstrap. A sudoers rule
   grants the bootstrap command permission to edit this file.

### Networking

- `user-v2`: VM↔VM reachability to every cluster VM. Rootless, no host config.
- `shared`: makes the agent VM reachable from the host and from kind. kind
  resolves/reaches the `shared` network directly.
- Host `/etc/hosts` maps the agent hostname → static IP, so name resolution is
  a single stable entry instead of per-VM bookkeeping.
- Guest→host reachability (agent → host `limactl`) relies on Lima's
  `networkOpts.hostLoopback` / gateway path.

### Bootstrap

`lima-ctl-agent start` (run once on the host):

1. Create the agent VM from the published template.
2. Assign/pin the static IP.
3. Write the single `/etc/hosts` entry (via the sudoers-granted helper).

After bootstrap the agent VM is self-managing: auto-start,
singleton, and the agent inside it does everything.

### Teardown

`lima-ctl-agent stop` / `delete` removes the VM. The only host artifact is the
`/etc/hosts` entry, removed independently. The VM environment is fully under
our control, so removal leaves no trace.

## Changes

- `cmd/limactl-agent`: add the `lima-ctl-agent` plugin entrypoint and `start`
  subcommand.
- New: published VM template (cloud-init installs and starts `limactl-agent` as a
  service, attaches `user-v2` + `shared`, pins the static IP).
- Controller wiring: point at the agent VM's address.
- Host bootstrap: sudoers rule + single `/etc/hosts` entry.

## Open questions / assumptions

- **kind networking:** assumed kind can route to the `shared` network. Verify
  how kind's containers reach the `shared` bridge.
- **guest→host SSH:** the agent relies on Lima guest→host connectivity
  (`hostLoopback`/gateway). Confirm the host `sshd` is reachable and key
  exchange is provisioned by the template.
- **Static IP assignment:** how the static IP is pinned (Lima config vs DHCP
  reservation) is TBD.