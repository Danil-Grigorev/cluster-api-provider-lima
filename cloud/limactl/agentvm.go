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

import "strconv"

// The agent VM: the dedicated Lima VM in which lima-agent runs. Its address
// and host artifacts are fixed, so the controller and the host resolve the
// agent through one stable entry.
const (
	// AgentVMName is the Lima instance name of the agent VM.
	AgentVMName = "lima-agent"
	// AgentHostname is the agent VM's guest hostname, and the name its
	// /etc/hosts entry maps to the static address.
	AgentHostname = "lima-agent"
	// AgentPort is the TCP port the agent listens on inside the agent VM.
	AgentPort = 9785
	// AgentStaticIP is the address pinned to the agent VM on the shared
	// network; the guest applies it statically so the address never
	// changes.
	AgentStaticIP = "192.168.105.77"
	// AgentSharedMAC is the MAC address pinned to the agent VM's shared
	// network interface.
	AgentSharedMAC = "52:55:55:00:00:77"
	// AgentHostsHelper is the sudoers-granted helper that manages the
	// agent VM's single /etc/hosts entry.
	AgentHostsHelper = "/usr/local/libexec/lima-agent/hosts-entry"
	// AgentHostsSudoers is the sudoers file granting the helper passwordless
	// permission to edit /etc/hosts.
	AgentHostsSudoers = "/etc/sudoers.d/lima-agent-hosts"
	// AgentHostsDir is the directory holding the hosts helper.
	AgentHostsDir = "/usr/local/libexec/lima-agent"
)

// AgentEndpoint returns the controller-facing endpoint of the agent VM.
func AgentEndpoint() string {
	return "http://" + AgentStaticIP + ":" + strconv.Itoa(AgentPort)
}
