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
	"fmt"
	"strings"
)

// ignitionMarker identifies an Ignition bootstrap document, which cloud-init cannot consume.
const ignitionMarker = "ignitionVersion"

// callerConfigPath is the guest path of the caller's cloud-config.
const callerConfigPath = "/etc/lima-cai/user-cloud-config.yaml"

// applyScriptPath is the guest path of the apply script.
const applyScriptPath = "/usr/local/sbin/lima-cai-apply-cloud-config"

// applyScript merges the caller's cloud-config into a NoCloud seed,
// reboots once, and on the post-handoff boot signals completion.
//
//go:embed scripts/apply-cloud-config.sh
var applyScript string

// triggerScript runs the apply script after cloud-final and defers Lima's
// boot-completion signal until after the handoff reboot.
//
//go:embed scripts/reboot-trigger.sh
var triggerScript string

// ValidateBootstrapFormat validates bootstrap format.
func ValidateBootstrapFormat(data string) error {
	if strings.Contains(data, ignitionMarker) {
		return fmt.Errorf("ignition bootstrap format is not supported; use format: cloud-config")
	}

	return nil
}

// BuildSeedfromProvisions packages a cloud-config bootstrap document with
// lima built in.
func BuildSeedfromProvisions(data string) []Provision {
	return []Provision{
		{
			Mode:        "data",
			Path:        callerConfigPath,
			Content:     data,
			Permissions: "0600",
		},
		{
			Mode:        "data",
			Path:        applyScriptPath,
			Content:     applyScript,
			Permissions: "0755",
		},
		{Mode: "system", Script: triggerScript},
	}
}
