# limactl-agent

Host-side daemon managing Lima instances for the cluster-api-provider-lima controller. Serves HTTP over a Unix socket, shells out to `limactl`; the only way the controller touches the host.

## Socket

Fixed path: `/tmp/lima-agent/agent.sock`. No authentication.

## Endpoints

| Method | Path | Description |
| --- | --- | --- |
| GET | `/healthz` | Liveness probe; returns `ok`. |
| GET | `/v1/host` | Lima defaults from the host (CPUs, memory, arch, OS, VM type). |
| GET | `/v1/instances/{name}` | Instance status: instance, operation in flight, leased network IPs. |
| POST | `/v1/instances/{name}/start` | Start asynchronously from the request's template. |
| POST | `/v1/instances/{name}/prepare` | Create to populate the base image cache, then delete without booting. |
| DELETE | `/v1/instances/{name}` | Stop and remove asynchronously. |
| PUT | `/v1/instances/{name}/lb-config` | Write load balancer config into the host-side config directory. |

Errors are JSON `{"error": "..."}`; `409` for a concurrent op on one instance, `404` if missing.

## Usage

```
limactl-agent [--limactl <path>] [--op-timeout <duration>]
```

Runs in the foreground. `--limactl` defaults to PATH, `--op-timeout` to 15m per limactl operation.

### install

```
limactl-agent install [--limactl <path>] [--op-timeout <duration>] [--provider] [--namespace <ns>]
```

Registers the agent with launchd (macOS) or a systemd user unit (Linux) and starts it. `--provider` also scaffolds the `InfrastructureProvider` CR into `--namespace` (default `cali-system`).

### uninstall

```
limactl-agent uninstall
```

Stops and removes the registration.