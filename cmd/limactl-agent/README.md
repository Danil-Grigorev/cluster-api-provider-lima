# limactl-agent

Host-side HTTP API managing Lima instances on behalf of the in-cluster
cluster-api-provider-lima controller. It serves requests over a Unix socket,
shells out to `limactl`, and is the only way the controller touches the host.

## Socket

The agent listens on the fixed Unix socket:

```
/tmp/lima-agent/agent.sock
```

There is no authentication: connecting to the socket is the only requirement.

## Endpoints

| Method | Path | Description |
| --- | --- | --- |
| GET | `/healthz` | Liveness probe; returns `ok`. |
| GET | `/v1/host` | Lima built-in defaults derived from the host (CPUs, memory, arch, OS, VM type). |
| GET | `/v1/instances/{name}` | Instance status: the Lima instance, any operation in flight, and leased network IPs. |
| POST | `/v1/instances/{name}/start` | Asynchronously start the instance from the request's template. |
| POST | `/v1/instances/{name}/prepare` | Asynchronously create the instance to populate its base image cache, then delete it without booting. |
| DELETE | `/v1/instances/{name}` | Asynchronously stop and remove the instance. |
| PUT | `/v1/instances/{name}/lb-config` | Write the load balancer config into the instance's host-side config directory. |

Concurrent operations on one instance return `409`; a missing instance returns
`404`. Errors are JSON: `{"error": "..."}`.

## Usage

```
limactl-agent [--limactl <path>] [--op-timeout <duration>]
```

Runs the daemon in the foreground on the socket above.

### install

```
limactl-agent install [--limactl <path>] [--op-timeout <duration>] [--provider] [--namespace <ns>]
```

Registers the agent with the host service manager (a launchd LaunchAgent on
macOS, a systemd user unit on Linux) and starts it. With `--provider`, it also
scaffolds the `InfrastructureProvider` CR with the agent socket mount into
`--namespace` (default `cali-system`).

### uninstall

```
limactl-agent uninstall
```

Stops, disables and removes the agent registration.