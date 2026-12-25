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
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// MaxInstanceNameLen is the maximum length of a Lima instance name.
const MaxInstanceNameLen = 63

// SanitizeInstanceName derives a Lima instance name from a namespace and object name, matching limactl-agent's constraint ^[a-z0-9][a-z0-9-]{0,62}$; over-long names are truncated and suffixed with a hash to stay unique.
func SanitizeInstanceName(namespace, name string) string {
	raw := strings.ToLower(namespace + "-" + name)

	var builder strings.Builder

	builder.Grow(len(raw))

	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			builder.WriteRune(r)
		default:
			builder.WriteRune('-')
		}
	}

	s := builder.String()
	if s == "" || s[0] == '-' {
		s = "l" + s
	}

	if len(s) > MaxInstanceNameLen {
		sum := sha256.Sum256([]byte(raw))
		s = s[:MaxInstanceNameLen-9] + "-" + hex.EncodeToString(sum[:])[:8]
	}

	return s
}
