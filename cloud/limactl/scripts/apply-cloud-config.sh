#!/bin/sh
set -eu

settings=/etc/cloud/cloud.cfg.d/99-lima-cai-seedfrom.cfg
if [ -f "$settings" ]; then
	instance_id=$(cloud-init query v1.instance_id)
	mv "$settings" "${settings%.cfg}.applied"
	rm -f /run/lima-reboot-required
	echo "Caller cloud-config applied."
	printf '%s\n' "$instance_id" > /run/lima-boot-done
	exit 0
fi

cidata=/mnt/lima-cidata
seed=/var/lib/lima-cai/seed
umask 077
mkdir -p "$seed"
cp "$cidata/meta-data" "$cidata/network-config" "$seed/"

write_content() {
	encoded=$(base64 < "$1")
	printf '  content: !!binary |\n'
	printf '%s\n' "$encoded" | sed 's/^/    /'
}

{
	printf '%s\n' '#cloud-config-archive' '- filename: lima.yaml' \
		'  type: text/cloud-config'
	write_content "$cidata/user-data"
	printf '%s\n' '- filename: caller.yaml' '  type: text/cloud-config' \
		'  Merge-Type: list(append)+dict(recurse_array)+str()'
	write_content /etc/lima-cai/user-cloud-config.yaml
} > "$seed/user-data"

temporary=${settings%.cfg}.tmp
printf 'datasource:\n  NoCloud:\n    seedfrom: file://%s/\n' "$seed" > "$temporary"
mv "$temporary" "$settings"

echo "Rebooting to apply the caller's cloud-config."
exec cloud-init clean --reboot
