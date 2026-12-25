# Design: autostart for limactl-agent

Status: implemented. Scope: `cmd/limactl-agent`.

## 1. Problem

`limactl-agent` is a long-running HTTP daemon. If the host reboots or the user
logs out and back in, the agent is gone and the in-cluster controller loses
its host-side API. We want the agent to be started automatically at login
and kept alive by the host's service manager.

## 2. Goal / non-goals

Goal:

- `limactl-agent` registers itself with the host service manager — a launchd
  LaunchAgent on macOS, a systemd user service on Linux — so it starts at
  login and is restarted if it crashes.

Non-goals:

- No per-instance autostart. Lima instances are not registered with the
  service manager; they are managed by the agent exactly as today.
- No boot-time startup (login-time only).
- No Windows.

## 3. Design

### 3.1 New subcommands

`limactl-agent` gains two subcommands next to the existing daemon mode:

```console
limactl-agent install      # write the unit file, enable and start it
limactl-agent uninstall    # stop, disable and remove the unit file
```

Running `limactl-agent` with no subcommand behaves as today (run the daemon in
the foreground). The subcommands resolve the agent's own binary path via
`os.Executable()` and use the same flags as the daemon (`-listen`,
`-limactl`, `-op-timeout`), so the unit file renders whatever the operator
passed.

### 3.2 macOS — launchd LaunchAgent

`install` writes a plist to:

```text
~/Library/LaunchAgents/com.github.cluster-api-provider-lima.agent.plist
```

Example:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>com.github.cluster-api-provider-lima.agent</string>
	<key>ProgramArguments</key>
	<array>
		<string>/usr/local/bin/limactl-agent</string>
		<string>-listen</string>
		<string>127.0.0.1:9785</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>StandardErrorPath</key>
	<string>/Users/alice/Library/Logs/limactl-agent.err.log</string>
	<key>StandardOutPath</key>
	<string>/Users/alice/Library/Logs/limactl-agent.out.log</string>
</dict>
</plist>
```

- `RunAtLoad` starts the agent at login.
- `KeepAlive.SuccessfulExit = false` restarts it if it crashes; a clean
  exit (e.g. `uninstall` stopping it) is respected.

`install` then enables and bootstraps the job:

```console
launchctl enable gui/501/com.github.cluster-api-provider-lima.agent
launchctl bootstrap gui/501 ~/Library/LaunchAgents/com.github.cluster-api-provider-lima.agent.plist
```

`uninstall` reverses this:

```console
launchctl bootout gui/501/com.github.cluster-api-provider-lima.agent
rm ~/Library/LaunchAgents/com.github.cluster-api-provider-lima.agent.plist
```

### 3.3 Linux — systemd user unit

`install` writes a unit to:

```text
~/.config/systemd/user/limactl-agent.service
```

Example:

```ini
[Unit]
Description=Host-side agent for cluster-api-provider-lima

[Service]
ExecStart=/usr/local/bin/limactl-agent -listen 127.0.0.1:9785
Restart=on-failure

[Install]
WantedBy=default.target
```

`install` enables and starts it:

```console
systemctl --user daemon-reload
systemctl --user enable --now limactl-agent.service
```

`uninstall` reverses this:

```console
systemctl --user stop limactl-agent.service
systemctl --user disable limactl-agent.service
rm ~/.config/systemd/user/limactl-agent.service
systemctl --user daemon-reload
```

If systemd user sessions are unavailable (`systemctl --user` fails),
`install` reports the error and exits non-zero.

### 3.4 Implementation

Two small build-tagged files in `cmd/limactl-agent`:

- `autostart_darwin.go` — renders and manages the LaunchAgent plist with
  `launchctl`.
- `autostart_linux.go` — renders and manages the systemd user unit with
  `systemctl`.

Both expose the same two operations used by the subcommands:

```go
type autostartManager interface {
	Install(bin string, args []string) error
	Uninstall() error
}
```

The unit files are embedded templates rendered with the agent's own binary
path and flags; no Lima internals are reused.

## 4. What does not change

- Instance lifecycle stays as-is: `POST /v1/instances/{name}/start` runs
  `limactl start <name>` and tracks the operation; `DELETE` stops and
  removes the instance.
- No per-instance service units, no changes to `cloud/limactl`.

## 5. Implementation steps

1. [x] Add `autostart.go` (interface + subcommand dispatch),
   `autostart_darwin.go`, `autostart_linux.go` to `cmd/limactl-agent`.
2. [x] Wire `install` / `uninstall` subcommands in `main.go`.
3. [x] Cover plist/unit rendering with tests (golden files); command execution
   itself is exercised manually on macOS and Linux.