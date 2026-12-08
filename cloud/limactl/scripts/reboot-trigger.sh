#!/bin/sh
set -eu
if [ -f /etc/cloud/cloud.cfg.d/99-lima-cai-seedfrom.applied ]; then
	exit 0
fi
touch "$LIMA_REBOOT_REQUIRED"
exec systemd-run --no-block --unit=lima-cai-cloud-config \
	--property=After=cloud-final.service \
	--property=Requires=cloud-final.service \
	--property=StandardOutput=journal+console \
	/usr/local/sbin/lima-cai-apply-cloud-config
