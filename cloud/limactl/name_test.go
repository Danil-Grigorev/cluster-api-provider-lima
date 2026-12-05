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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SanitizeInstanceName", func() {
	DescribeTable("sanitizes namespace and name into a Lima-safe name",
		func(namespace, name, want string) {
			got := SanitizeInstanceName(namespace, name)
			Expect(got).To(Equal(want), "SanitizeInstanceName(%q, %q) = %q, want %q", namespace, name, got, want)
			Expect(got).To(MatchRegexp(`^[a-z0-9][a-z0-9-]{0,62}$`), "sanitized name %q must be a valid Lima instance name", got)
			Expect(len(got)).To(BeNumerically("<=", MaxInstanceNameLen), "sanitized name %q is %d chars, must not exceed %d", got, len(got), MaxInstanceNameLen)
		},
		Entry("simple", "default", "quick-start-control-plane", "default-quick-start-control-plane"),
		Entry("dots and upper-case", "Default", "My.Machine_1", "default-my-machine-1"),
	)

	It("hashes long names so the result stays unique and within the limit", func() {
		got := SanitizeInstanceName(strings.Repeat("n", 40), strings.Repeat("m", 40))
		Expect(got).To(MatchRegexp(`^[a-z0-9][a-z0-9-]{0,62}$`), "hashed name %q must be a valid Lima instance name", got)
		Expect(len(got)).To(Equal(MaxInstanceNameLen), "hashed name %q is %d chars, want exactly %d (truncated body + hash suffix)", got, len(got), MaxInstanceNameLen)
	})

	It("is deterministic", func() {
		a := SanitizeInstanceName("ns", strings.Repeat("x", 80))
		b := SanitizeInstanceName("ns", strings.Repeat("x", 80))
		Expect(a).To(Equal(b), "SanitizeInstanceName must be deterministic for identical inputs")

		c := SanitizeInstanceName("ns", strings.Repeat("x", 79)+"y")
		Expect(a).NotTo(Equal(c), "SanitizeInstanceName must produce different names for different inputs (no hash collisions)")
	})
})
