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

package main

import "testing"

func TestMacEqual(t *testing.T) {
	tests := map[string]struct {
		a, b string
		want bool
	}{
		"equal padded": {
			a:    "52:55:55:45:07:ad",
			b:    "52:55:55:45:07:ad",
			want: true,
		},
		"unpadded octets": {
			a:    "52:55:55:45:07:ad",
			b:    "52:55:55:45:7:ad",
			want: true,
		},
		"case insensitive": {
			a:    "52:55:55:45:07:AD",
			b:    "52:55:55:45:07:ad",
			want: true,
		},
		"different addresses": {
			a:    "52:55:55:45:07:ad",
			b:    "52:55:55:45:07:ae",
			want: false,
		},
		"other separator": {
			a:    "52:55:55:45:07:ad",
			b:    "52-55-55-45-07-ad",
			want: true,
		},
		"malformed": {
			a:    "52:55:55:45:07:ad",
			b:    "52:55:55:45:07",
			want: false,
		},
		"both malformed": {
			a:    "garbage",
			b:    "nonsense",
			want: false,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := macEqual(tt.a, tt.b); got != tt.want {
				t.Errorf("macEqual(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
			}
		})
	}
}
