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
	"errors"
	"fmt"
	"strings"

	"sigs.k8s.io/yaml"
)

// bootstrapScriptHeader prefixes the generated guest script. The guest's
// boot.sh places all data provisions before running the provisioning
// scripts, so the script can reference the delivered files.
const bootstrapScriptHeader = "#!/bin/bash\nset -eux\n"

// templateMarker is the Go text/template opener; Lima processes the content
// and the script of provision entries through a Go template, so a literal
// marker would be interpolated and must be rejected.
const templateMarker = "{{"

// cloudConfig is the subset of a CAPI KubeadmConfig cloud-config document
// that this provider translates. Other cloud-init sections (users, ntp,
// disk_setup, mounts, ...) are not translated: v1 scope is write_files and
// runcmd only.
type cloudConfig struct {
	WriteFiles []cloudConfigFile `json:"write_files"`
	Files      []cloudConfigFile `json:"files"`
	Runcmd     []string          `json:"runcmd"`
}

// cloudConfigFile is one write_files entry.
type cloudConfigFile struct {
	Path        string `json:"path"`
	Content     string `json:"content"`
	Encoding    string `json:"encoding"`
	Owner       string `json:"owner"`
	Permissions string `json:"permissions"`
}

// ConvertBootstrapData converts CAPI KubeadmConfig cloud-config bootstrap
// data into Lima provision entries: one "data" entry per write_files item,
// followed by a trailing "system" entry whose script runs the runcmd
// commands (the kubeadm init/join invocation and the pre/post hooks).
//
// Only the kubeadm-relevant subset of cloud-init is supported; other
// sections are ignored. The "files" section and encoded ("encoding")
// write_files entries are rejected: their content would be written
// verbatim. Content and commands must not contain a Go text/template
// expression ("{{"), which Lima would interpolate.
func ConvertBootstrapData(data string) ([]Provision, error) {
	var cc cloudConfig
	if err := yaml.Unmarshal([]byte(data), &cc); err != nil {
		return nil, fmt.Errorf("failed to parse bootstrap cloud-config: %w", err)
	}
	if len(cc.Files) > 0 {
		return nil, errors.New(`bootstrap cloud-config uses the unsupported "files" section; only "write_files" is supported`)
	}
	if len(cc.WriteFiles) == 0 && len(cc.Runcmd) == 0 {
		return nil, errors.New("bootstrap cloud-config contains neither write_files nor runcmd")
	}

	var provisions []Provision
	for _, f := range cc.WriteFiles {
		if f.Encoding != "" {
			return nil, fmt.Errorf("write_files entry %q has encoding %q, which is not supported", f.Path, f.Encoding)
		}
		if strings.Contains(f.Content, templateMarker) {
			return nil, fmt.Errorf("write_files entry %q contains a Go template expression, which Lima would interpolate", f.Path)
		}
		provisions = append(provisions, Provision{
			Mode:        "data",
			Path:        f.Path,
			Content:     f.Content,
			Owner:       f.Owner,
			Permissions: f.Permissions,
		})
	}

	if len(cc.Runcmd) > 0 {
		script := bootstrapScriptHeader + strings.Join(cc.Runcmd, "\n") + "\n"
		if strings.Contains(script, templateMarker) {
			return nil, errors.New("runcmd contains a Go template expression, which Lima would interpolate")
		}
		provisions = append(provisions, Provision{Mode: "system", Script: script})
	}
	return provisions, nil
}
