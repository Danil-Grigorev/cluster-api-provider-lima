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
	"regexp"
	"strings"
	"testing"
)

var limaNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func TestSanitizeInstanceName(t *testing.T) {
	tests := map[string]struct {
		namespace string
		name      string
		want      string
	}{
		"simple": {
			namespace: "default",
			name:      "quick-start-control-plane",
			want:      "default-quick-start-control-plane",
		},
		"dots-and-upper-case": {
			namespace: "Default",
			name:      "My.Machine_1",
			want:      "default-my-machine-1",
		},
		"long-names-get-hashed-suffix": {
			namespace: strings.Repeat("n", 40),
			name:      strings.Repeat("m", 40),
			want:      "", // checked below
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got := SanitizeInstanceName(tt.namespace, tt.name)
			if tt.want != "" && got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
			if !limaNameRE.MatchString(got) {
				t.Fatalf("result %q does not match %s", got, limaNameRE)
			}
			if len(got) > MaxInstanceNameLen {
				t.Fatalf("result %q is longer than %d chars", got, MaxInstanceNameLen)
			}
		})
	}
}

func TestSanitizeInstanceNameDeterministic(t *testing.T) {
	a := SanitizeInstanceName("ns", strings.Repeat("x", 80))
	b := SanitizeInstanceName("ns", strings.Repeat("x", 80))
	if a != b {
		t.Fatalf("expected deterministic result, got %q and %q", a, b)
	}
	c := SanitizeInstanceName("ns", strings.Repeat("x", 79)+"y")
	if a == c {
		t.Fatal("expected different names to produce different results")
	}
}
