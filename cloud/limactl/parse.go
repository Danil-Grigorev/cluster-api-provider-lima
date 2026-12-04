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
	"encoding/json"
	"strings"
)

// parseInstances parses the output of "limactl list --format json".
// Older limactl versions print one JSON object per line, newer ones may
// print a JSON array; both are handled here.
func parseInstances(out string) ([]Instance, error) {
	out = strings.TrimSpace(out)
	if out == "" {
		return nil, nil
	}
	if strings.HasPrefix(out, "[") {
		var instances []Instance
		if err := json.Unmarshal([]byte(out), &instances); err != nil {
			return nil, err
		}
		return instances, nil
	}
	var instances []Instance
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var instance Instance
		if err := json.Unmarshal([]byte(line), &instance); err != nil {
			return nil, err
		}
		instances = append(instances, instance)
	}
	return instances, nil
}
