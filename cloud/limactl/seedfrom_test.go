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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("BuildSeedfromProvisions", func() {
	const cloudConfig = `#cloud-config
runcmd:
  - touch /run/runcmd-marker
`

	It("returns the caller config, apply script and reboot trigger", func() {
		provisions := BuildSeedfromProvisions(cloudConfig)
		Expect(provisions).To(HaveLen(3))

		Expect(provisions[0].Mode).To(Equal("data"))
		Expect(provisions[0].Path).To(Equal(callerConfigPath))
		Expect(provisions[0].Permissions).To(Equal("0600"))

		Expect(provisions[1].Mode).To(Equal("data"))
		Expect(provisions[1].Path).To(Equal(applyScriptPath))
		Expect(provisions[1].Permissions).To(Equal("0755"))

		Expect(provisions[2].Mode).To(Equal("system"))
		Expect(provisions[2].Script).NotTo(BeEmpty())
	})

	It("passes the caller config through byte-exact", func() {
		raw := "#cloud-config\nmerge-helpers:\n  - !!binary |\n    aGVsbG8=\n"
		provisions := BuildSeedfromProvisions(raw)
		Expect(provisions[0].Content).To(Equal(raw))
	})
})

var _ = Describe("ValidateBootstrapFormat", func() {
	It("rejects ignition bootstrap data", func() {
		ignition := `{"ignitionVersion": 3, "ignition": {"version": "3.4.0"}}`
		err := ValidateBootstrapFormat(ignition)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("ignition"))
	})

	It("accepts cloud-config bootstrap data", func() {
		Expect(ValidateBootstrapFormat("#cloud-config\n")).NotTo(HaveOccurred())
	})
})
