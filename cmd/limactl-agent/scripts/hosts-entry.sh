#!/bin/bash
# hosts-entry manages the agent VM's single /etc/hosts entry.
#
# Usage: hosts-entry.sh set <ip> <hostname>
#        hosts-entry.sh unset <hostname>
#
# The entry lives in a marked block so it can be rewritten and removed
# without touching the rest of /etc/hosts. This script is installed under
# /usr/local/libexec with a sudoers rule granting passwordless execution;
# it must stay side-effect free apart from the marked block.

set -eu

HOSTS=/etc/hosts
BEGIN="# BEGIN lima-agent"
END="# END lima-agent"

usage() {
	echo "usage: hosts-entry.sh set <ip> <hostname> | unset <hostname>" >&2
	exit 2
}

strip_block() {
	awk -v begin="$BEGIN" -v end="$END" '
		$0 == begin { inblock = 1; next }
		$0 == end { inblock = 0; next }
		!inblock { print }
	' "$HOSTS" > "$HOSTS.tmp"
	mv "$HOSTS.tmp" "$HOSTS"
}

[ $# -ge 1 ] || usage

case "$1" in
set)
	[ $# -eq 3 ] || usage
	ip=$2
	hostname=$3
	strip_block
	{
		echo "$BEGIN"
		echo "$ip $hostname"
		echo "$END"
	} >> "$HOSTS"
	;;
unset)
	[ $# -eq 2 ] || usage
	strip_block
	;;
*)
	usage
	;;
esac