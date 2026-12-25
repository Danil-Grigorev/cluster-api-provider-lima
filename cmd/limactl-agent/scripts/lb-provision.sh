#!/bin/bash
set -eux -o pipefail
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y haproxy
# The config lives on the /etc/capl mount; point the package's config path
# at it so the haproxy service reads the mounted config.
ln -sfn /etc/capl/haproxy.cfg /etc/haproxy/haproxy.cfg
# inotify on the virtiofs mount fires without real config changes, so
# reloads are driven by a timer and guarded by a config checksum.
cat <<'EOF' >/usr/local/sbin/haproxy-reload
#!/bin/bash
cfg=/etc/capl/haproxy.cfg
state=/run/haproxy-reload.sha
sum=$(sha256sum "$cfg" 2>/dev/null | cut -d" " -f1)
[ -n "$sum" ] || exit 0
[ "$sum" = "$(cat "$state" 2>/dev/null)" ] && exit 0
haproxy -c -f "$cfg" || exit 1
systemctl reload-or-restart haproxy
printf %s "$sum" > "$state"
EOF
chmod +x /usr/local/sbin/haproxy-reload
cat <<'EOF' >/etc/systemd/system/haproxy-reload.service
[Unit]
Description=Reload HAProxy when its configuration changes
StartLimitIntervalSec=0

[Service]
Type=oneshot
ExecStart=/usr/local/sbin/haproxy-reload
EOF
cat <<'EOF' >/etc/systemd/system/haproxy-reload.timer
[Unit]
Description=Check the HAProxy configuration for changes

[Timer]
OnBootSec=10s
OnUnitActiveSec=5s

[Install]
WantedBy=timers.target
EOF
systemctl daemon-reload
systemctl enable --now haproxy-reload.timer
systemctl enable haproxy
# The config may be missing or invalid at boot; the timer brings HAProxy up
# once a valid config is in place.
systemctl restart haproxy || true
