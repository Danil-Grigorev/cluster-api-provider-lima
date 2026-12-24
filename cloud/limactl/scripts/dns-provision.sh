#!/bin/bash
set -eux -o pipefail

# Route .local lookups through the interface DNS instead of mDNS multicast,
# which does not cross VMs.
resolvectl domain eth0 '~local'