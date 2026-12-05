# lima-hostapi — Plan

A single self-daemonizing executable, shipped as a lima plugin (`lima-hostapi`), that
exposes lima instance lifecycle operations (create / start / stop / delete / list) as an
HTTP API on the host loopback interface. No supervisor, no systemd/launchd requirement:
the binary maintains its own PID/state file, and restart is manual (`serve` again).

## Why this shape

- Lima has no API of any kind — only the `limactl` CLI and importable `pkg/` Go packages.
- The caller is a pod in a kind cluster running on the same host; the only channels are
  loopback HTTP, mounted-dir file queues, or a host daemon that dials out. We chose the
  simplest: a loopback HTTP daemon.
- A lima plugin is just an executable named `lima-<name>` discovered in limactl's own
  directory, `$PATH`, or `<prefix>/libexec/lima` (or `lib/lima` on Homebrew). No registry,
  no install step — distribution is "put the binary somewhere discoverable" (Homebrew tap
  or manual copy).
- Daemonization is self-managed: process starts, writes state, detaches; if it dies,
  `limactl hostapi serve` is run again. No launchd/systemd coupling.

## Binary: `lima-hostapi`

Single Go binary, subcommands via plain `os.Args` dispatch (no cobra needed):

| Command | Behavior |
|---|---|
| `limactl hostapi serve` | Idempotent start. If already running (live PID in state file), print status and exit 0. Otherwise: re-exec self with `--foreground`, `Setsid`, stdio redirected to a log file; parent polls until state file is written, then exits 0. |
| `limactl hostapi serve --foreground` | Internal mode: the actual daemon. Writes state file, starts HTTP server, blocks. |
| `limactl hostapi status` | Read state file; liveness-check via `syscall.Kill(pid, 0)` (+ boot-time sanity check); print `running (pid=N, since=..., port=...)` or `not running`. Exit code 0/1 for scripting. |
| `limactl hostapi stop` | Read state file, `SIGTERM` the PID, wait briefly, remove state file. `--force` for `SIGKILL`. Tolerate already-dead (stale state file → just clean up). |

### State file

JSON at `<UserConfigDir>/lima-hostapi/state.json` (macOS: `~/Library/Application Support/lima-hostapi/`):

```json
{
  "pid": 12345,
  "started_at": "2026-01-01T12:00:00Z",
  "addr": "127.0.0.1:7443",
  "version": "v0.1.0"
}
```

- Written by the daemon after the listener is bound (never before — a bound port is the
  only proof of liveness).
- Removed on clean shutdown.
- Stale-state handling: PID reuse / dead PID detected at `status`/`stop`/`serve` time;
  state file is treated as garbage and overwritten.
- Log file next to it: `lima-hostapi.log` (daemon's stdout/stderr).

## HTTP API (127.0.0.1 only)

All operations serialized by a single mutex (the lima packages share PID files, locks,
and the host agent; concurrent ops on one instance race).

| Method & path | lima call | Notes |
|---|---|---|
| `GET /health` | — | `{status, pid, uptime, version}` |
| `GET /instances` | `store.Inspect` per instance dir | List all instances with status (dirnames under lima home) |
| `POST /instances` | `instance.Create(ctx, name, yamlConfig, false)` | Body: `{"name": "...", "config": "<lima.yaml>"}` |
| `POST /instances/{name}/start` | `instance.Start(ctx, inst, false, false)` | Host agent launched in background (foreground=false) |
| `POST /instances/{name}/stop` | `instance.StopGracefully` / `?force=true` → `StopForcibly` | |
| `DELETE /instances/{name}?force=true` | `instance.Delete(ctx, inst, force)` | Respects `Protected` flag (returns 409, mirrors limactl behavior) |

- Bind address/port: default `127.0.0.1:7443`, override via `HOSTAPI_ADDR` env or
  `--addr` flag on `serve`.
- Auth: optional shared token — if `<state dir>/token` exists, require
  `X-Hostapi-Token` header on every request. Loopback binding is the primary defense;
  token is defense in depth.
- Errors mapped to status codes: 404 unknown instance, 409 conflict (protected / wrong
  status / already exists), 500 everything else, with lima's error message in the body.

## Dependencies

- `github.com/lima-vm/lima/v2` (pin the version; `pkg/` is not a stability-guaranteed API)
  - `pkg/instance` — Create/Start/Stop/Delete
  - `pkg/store` — Inspect
  - `pkg/limatype`, `pkg/limatmpl` — types / template resolution if config comes from a template name
- stdlib `net/http`, `os/exec`, `syscall` — nothing else.

## Distribution

- Naming: `lima-hostapi` → auto-appears as `limactl hostapi` (discovery: limactl's dir,
  `$PATH`, `<prefix>/libexec/lima` / `lib/lima`).
- Recommended: Homebrew tap (formula builds per OS/arch; works macOS + Linuxbrew).
- Fallback: installer script that copies the binary next to `limactl` or into
  `/usr/local/bin`. No `~/.lima/plugins` convention exists — those dirs are NOT scanned.
- Optional: `<limactl-desc>` tag in a wrapper script for the description shown in
  `limactl` help (cosmetic).

## Operational caveats (accepted by design)

1. **No supervision** — process dies on crash/reboot and stays dead until someone runs
   `limactl hostapi serve` again. `status` exit codes make this detectable from scripts
   (e.g., a kind pre-install hook can check and restart).
2. **No boot persistence** — deliberately no launchd/systemd registration. If that's
   ever needed, it's an additive `install` subcommand, not a redesign.
3. **API drift** — pinned to a lima major version; upgrade requires re-testing.
4. **Concurrency** — one global mutex; throughput is irrelevant for this use case
   (create/delete of VMs), but long `Start` calls block other requests. Acceptable.
5. **Security** — the daemon can create/delete host VMs; loopback-only binding + token
   + (future) instance-name allowlist. Never expose beyond 127.0.0.1.

## Milestones

1. **M1 — skeleton**: module, subcommand dispatch, daemonize/re-exec, state file,
   `status`/`stop`, `GET /health`. Verify PID lifecycle manually.
2. **M2 — instance ops**: wire `pkg/instance` + `pkg/store` into the five endpoints,
   mutex serialization, error mapping. Test against a real lima instance on the host.
3. **M3 — plugin packaging**: name/discovery check (`limactl hostapi` shows up),
   token auth, log rotation truncation, Homebrew tap formula.
4. **M4 — consumer side**: kind-side client snippet (curl or tiny Go client) that the
   pod uses to drive create/delete, incl. restart-on-dead check.

## Open questions

- Instance-name allowlist in M3, or leave the surface open for now?
- Config input for `POST /instances`: raw lima.yaml body only, or also template names
  (`limatmpl`) resolved server-side?
- Default port 7443 — confirm nothing on the target hosts collides.