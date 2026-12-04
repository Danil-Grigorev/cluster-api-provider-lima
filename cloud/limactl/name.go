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

// MaxInstanceNameLen is the maximum length of a Lima instance name
// accepted by limactl and by lima-agent.
const MaxInstanceNameLen = 63

// SanitizeInstanceName returns a Lima instance name derived from a
// namespace and an object name. The result matches the constraint
// enforced by lima-agent: ^[a-z0-9][a-z0-9-]{0,62}$.
//
// The namespace is prefixed so instances of different clusters sharing
// one host do not collide. Names longer than MaxInstanceNameLen are
// truncated and suffixed with a short hash of the original name, keeping
// the result unique and deterministic.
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
	// The name must start with an alphanumeric character.
	if s == "" || s[0] == '-' {
		s = "l" + s
	}
	if len(s) > MaxInstanceNameLen {
		sum := sha256.Sum256([]byte(raw))
		s = s[:MaxInstanceNameLen-9] + "-" + hex.EncodeToString(sum[:])[:8]
	}
	return s
}
