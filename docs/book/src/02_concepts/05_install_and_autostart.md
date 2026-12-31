# Install and autostart

`limactl-agent install` registers the agent with the host service manager and starts it. Registration uses a user service with `RunAtLoad` enabled, so the agent runs at login and is kept alive.

Host package requirements are listed in [Prerequisites](../01_getting_started/01_prerequisites.md).

## macOS

The agent registers as a launchd user agent with label `com.github.cluster-api-provider-lima.agent` and plist at `~/Library/LaunchAgents/com.github.cluster-api-provider-lima.agent.plist`. The rendered service is:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Disabled</key>
	<false/>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		<string>/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
	</dict>
	<key>KeepAlive</key>
	<true/>
	<key>Label</key>
	<string>com.github.cluster-api-provider-lima.agent</string>
	<key>ProgramArguments</key>
	<array>
		<string>/usr/local/bin/limactl-agent</string>
		<string>--limactl</string>
		<string>/opt/homebrew/bin/limactl</string>
		<string>--op-timeout</string>
		<string>15m0s</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>SessionCreate</key>
	<false/>
	<key>StandardErrorPath</key>
	<string>/Users/alice/com.github.cluster-api-provider-lima.agent.err.log</string>
	<key>StandardOutPath</key>
	<string>/Users/alice/com.github.cluster-api-provider-lima.agent.out.log</string>
	</dict>
</plist>
```

## Linux

The agent registers as a systemd user unit `limactl-agent` at `~/.config/systemd/user/limactl-agent.service`. The rendered unit is:

```ini
[Unit]
Description=Host-side agent for cluster-api-provider-lima
ConditionFileIsExecutable=/usr/local/bin/limactl-agent

[Service]
StartLimitInterval=5
StartLimitBurst=10
ExecStart=/usr/local/bin/limactl-agent "--limactl" "/usr/local/bin/limactl" "--op-timeout" "15m0s"
Restart=always
RestartSec=120
EnvironmentFile=-/etc/sysconfig/limactl-agent

Environment=PATH=/usr/bin:/usr/local/bin:/usr/bin:/bin
[Install]
WantedBy=multi-user.target
```

## Provider CR

`--provider` scaffolds the `InfrastructureProvider` CR into `--namespace` (default `cali-system`), creating the namespace when missing. See [Installation](../01_getting_started/02_installation.md).

## Uninstall

`limactl-agent uninstall` stops the agent and removes its registration. With no registration file present, it does nothing.
