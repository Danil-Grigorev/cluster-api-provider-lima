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

var _ = Describe("ConvertBootstrapData", func() {
	const cloudConfig = `## template: jinja
#cloud-config
write_files:
-   path: /run/kubeadm/kubeadm.yaml
    owner: root:root
    permissions: '0640'
    content: |
      ---
      kind: InitConfiguration
-   path: /etc/kubernetes/cluster-ca-cert.pem
    owner: root:root
    permissions: '0644'
    content: |
      -----BEGIN CERTIFICATE-----
      MIIB
      -----END CERTIFICATE-----
runcmd:
  - "modprobe br_netfilter"
  - "kubeadm init --config /run/kubeadm/kubeadm.yaml -v 5 && echo success > /run/cluster-api/bootstrap-success.complete"
`

	It("translates write_files into data entries and runcmd into a trailing script", func() {
		provisions, err := ConvertBootstrapData(cloudConfig)
		Expect(err).NotTo(HaveOccurred())
		Expect(provisions).To(HaveLen(3))

		Expect(provisions[0]).To(Equal(Provision{
			Mode:        "data",
			Path:        "/run/kubeadm/kubeadm.yaml",
			Content:     "---\nkind: InitConfiguration\n",
			Owner:       "root:root",
			Permissions: "0640",
		}))
		Expect(provisions[1]).To(Equal(Provision{
			Mode:        "data",
			Path:        "/etc/kubernetes/cluster-ca-cert.pem",
			Content:     "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n",
			Owner:       "root:root",
			Permissions: "0644",
		}))
		Expect(provisions[2]).To(Equal(Provision{
			Mode: "system",
			Script: "#!/bin/bash\nset -eux\n" +
				"modprobe br_netfilter\n" +
				"kubeadm init --config /run/kubeadm/kubeadm.yaml -v 5 && echo success > /run/cluster-api/bootstrap-success.complete\n",
		}))
	})

	It("emits only a data entry when runcmd is absent", func() {
		provisions, err := ConvertBootstrapData("write_files:\n-   path: /etc/hosts\n    content: |\n      127.0.0.1 localhost\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(provisions).To(HaveLen(1))
		Expect(provisions[0].Mode).To(Equal("data"))
	})

	It("rejects a document with neither write_files nor runcmd", func() {
		_, err := ConvertBootstrapData("#cloud-config\n")
		Expect(err).To(HaveOccurred())
	})

	It("rejects invalid YAML", func() {
		_, err := ConvertBootstrapData("write_files: [unclosed")
		Expect(err).To(HaveOccurred())
	})

	It("rejects the unsupported files section", func() {
		_, err := ConvertBootstrapData("files:\n-   path: /etc/hosts\n    content: |\n      x\n")
		Expect(err).To(HaveOccurred())
	})

	It("rejects encoded write_files entries", func() {
		_, err := ConvertBootstrapData("write_files:\n-   path: /etc/hosts\n    encoding: b64\n    content: |\n      eA==\n")
		Expect(err).To(HaveOccurred())
	})

	It("rejects Go template expressions in file content", func() {
		_, err := ConvertBootstrapData("write_files:\n-   path: /etc/hosts\n    content: |\n      {{ .User }}\n")
		Expect(err).To(HaveOccurred())
	})

	It("rejects Go template expressions in runcmd", func() {
		_, err := ConvertBootstrapData("runcmd:\n  - \"echo {{ .User }}\"\n")
		Expect(err).To(HaveOccurred())
	})
})
