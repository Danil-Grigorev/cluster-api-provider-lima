#!/bin/bash
set -eux -o pipefail

# Pin guest DNS to the user-v2 network gateway.
#
# Instances attached to another managed network (e.g. shared) receive DHCP
# leases there as well, and that network's DHCP server advertises its own
# gateway as a DNS server. The guest resolver may order that server ahead
# of the user-v2 one, and the cluster's .internal names then stop
# resolving. The user-v2 gateway always answers them, so wait for the
# user-v2 NIC to be configured and pin resolv.conf to its gateway.

iface=eth0
gateway=""
for _ in $(seq 1 60); do
  gateway=$(ip -4 route show default dev "${iface}" 2>/dev/null | sed -nE 's/.*via ([0-9.]+).*/\1/p' | head -n1 || true)
  if [ -n "${gateway}" ]; then
    break
  fi
  sleep 2
done

if [ -z "${gateway}" ]; then
  echo "no default route on ${iface}: the user-v2 network is not attached" >&2
  exit 1
fi

# Keep the search domains the DHCP leases handed out, then replace a
# resolver-managed symlink with a static file so that no DHCP-provided
# DNS server can take precedence over the user-v2 one.
search=$(sed -nE 's/^(search|domain)[[:space:]].*/\0/p' /etc/resolv.conf 2>/dev/null | head -n1 || true)
rm -f /etc/resolv.conf
{
  echo "nameserver ${gateway}"
  if [ -n "${search}" ]; then
    echo "${search}"
  fi
} > /etc/resolv.conf