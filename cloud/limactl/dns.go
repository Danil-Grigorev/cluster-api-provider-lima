/*
Copyright 2026 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package limactl

import (
	_ "embed"
)

// dnsProvisionScript routes .local lookups through the guest's interface
// DNS instead of mDNS multicast, which does not cross VMs.
//
//go:embed scripts/dns-provision.sh
var dnsProvisionScript string

// DNSProvision returns the guest provisioning entry that routes .local
// lookups through the instance DNS.
func DNSProvision() Provision {
	return Provision{Mode: "system", Script: dnsProvisionScript}
}
