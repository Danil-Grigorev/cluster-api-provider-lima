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
	"testing"
)

func TestParseInstances(t *testing.T) {
	tests := map[string]struct {
		in       string
		wantLen  int
		wantName string
	}{
		"empty": {
			in:      "",
			wantLen: 0,
		},
		"ndjson": {
			in:      `{"name":"a","status":"Running","cpus":2}` + "\n" + `{"name":"b","status":"Stopped"}`,
			wantLen: 2,
		},
		"json-array": {
			in:       `[{"name":"a","status":"Running","cpus":2},{"name":"b","status":"Stopped"}]`,
			wantLen:  2,
			wantName: "a",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			instances, err := parseInstances(tt.in)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(instances) != tt.wantLen {
				t.Fatalf("got %d instances, want %d", len(instances), tt.wantLen)
			}
			if tt.wantName != "" && instances[0].Name != tt.wantName {
				t.Fatalf("got name %q, want %q", instances[0].Name, tt.wantName)
			}
		})
	}
}

func TestInstanceIsRunning(t *testing.T) {
	if !(Instance{Status: "Running"}).IsRunning() {
		t.Fatal("expected Running instance to report IsRunning")
	}
	if (Instance{Status: "Stopped"}).IsRunning() {
		t.Fatal("expected Stopped instance not to report IsRunning")
	}
}
