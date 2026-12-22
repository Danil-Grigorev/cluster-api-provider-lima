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

import (
	"context"
	"os"
	"path/filepath"

	"github.com/lima-vm/lima/v2/pkg/store"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"sigs.k8s.io/yaml"

	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
	"github.com/lima-vm/lima/v2/pkg/limatype"
)

var _ = Describe("createInstance provisions", func() {
	It("bakes HTML-escapable content into the instance template byte-exact", func(ctx context.Context) {
		limaHome, err := os.MkdirTemp("/tmp", "lima-prov")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = os.RemoveAll(limaHome) })
		GinkgoT().Setenv("LIMA_HOME", limaHome)

		tmplDir := filepath.Join(limaHome, "_templates")
		Expect(os.MkdirAll(tmplDir, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(tmplDir, "default.yaml"), []byte(validLimaYAML), 0o644)).To(Succeed())

		a := newAgent()
		content := "#cloud-config\n" +
			"write_files:\n" +
			"-   path: /run/x\n" +
			"    content: |\n" +
			"      a > b < c & d\n" +
			"runcmd:\n" +
			"  - echo \"quoted\" > /dev/console\n"

		_, err = a.createInstance(ctx, "provtest", limactl.StartRequest{
			Networks:  []limatype.Network{{Lima: "shared"}},
			Provision: []limactl.Provision{{Mode: "data", Path: "/etc/x.yaml", Content: content}},
		})
		Expect(err).NotTo(HaveOccurred())

		data, err := os.ReadFile(filepath.Join(store.Directory(), "provtest", "lima.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring(`\u003`), "the template must not carry JSON escape sequences")

		var tmpl struct {
			Provision []limactl.Provision `json:"provision"`
		}
		Expect(yaml.Unmarshal(data, &tmpl)).To(Succeed())
		Expect(tmpl.Provision).To(HaveLen(1))
		Expect(tmpl.Provision[0].Content).To(Equal(content))
	})
	It("bakes the load balancer provisioning script for the LB flavor", func(ctx context.Context) {
		limaHome, err := os.MkdirTemp("/tmp", "lima-lbprov")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = os.RemoveAll(limaHome) })
		GinkgoT().Setenv("LIMA_HOME", limaHome)

		tmplDir := filepath.Join(limaHome, "_templates")
		Expect(os.MkdirAll(tmplDir, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(tmplDir, "default.yaml"), []byte(validLimaYAML), 0o644)).To(Succeed())

		a := newAgent()
		_, err = a.createInstance(ctx, "lbprov", limactl.StartRequest{
			Networks: []limatype.Network{{Lima: "shared"}},
			Flavor:   limactl.FlavorLB,
		})
		Expect(err).NotTo(HaveOccurred())

		data, err := os.ReadFile(filepath.Join(store.Directory(), "lbprov", "lima.yaml"))
		Expect(err).NotTo(HaveOccurred())

		var tmpl struct {
			Provision []limactl.Provision `json:"provision"`
		}
		Expect(yaml.Unmarshal(data, &tmpl)).To(Succeed())
		Expect(tmpl.Provision).To(HaveLen(1))
		Expect(tmpl.Provision[0].Mode).To(Equal("system"))
		Expect(tmpl.Provision[0].Script).To(Equal(lbProvisionScript))
	})

	It("bakes the user-v2 DNS pin script when the user-v2 network is attached", func(ctx context.Context) {
		limaHome, err := os.MkdirTemp("/tmp", "lima-dnspin")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = os.RemoveAll(limaHome) })
		GinkgoT().Setenv("LIMA_HOME", limaHome)

		tmplDir := filepath.Join(limaHome, "_templates")
		Expect(os.MkdirAll(tmplDir, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(tmplDir, "default.yaml"), []byte(validLimaYAML), 0o644)).To(Succeed())

		a := newAgent()
		_, err = a.createInstance(ctx, "dnspin", limactl.StartRequest{
			Networks: []limatype.Network{{Lima: "shared"}, {Lima: "user-v2"}},
		})
		Expect(err).NotTo(HaveOccurred())

		data, err := os.ReadFile(filepath.Join(store.Directory(), "dnspin", "lima.yaml"))
		Expect(err).NotTo(HaveOccurred())

		var tmpl struct {
			Provision []limactl.Provision `json:"provision"`
		}
		Expect(yaml.Unmarshal(data, &tmpl)).To(Succeed())
		Expect(tmpl.Provision).To(ContainElement(HaveField("Script", Equal(userV2DNSPinScript))))
	})
	It("does not bake the user-v2 DNS pin script without the user-v2 network", func(ctx context.Context) {
		limaHome, err := os.MkdirTemp("/tmp", "lima-dnsnone")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = os.RemoveAll(limaHome) })
		GinkgoT().Setenv("LIMA_HOME", limaHome)

		tmplDir := filepath.Join(limaHome, "_templates")
		Expect(os.MkdirAll(tmplDir, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(tmplDir, "default.yaml"), []byte(validLimaYAML), 0o644)).To(Succeed())

		a := newAgent()
		_, err = a.createInstance(ctx, "dnsnone", limactl.StartRequest{
			Networks: []limatype.Network{{Lima: "shared"}},
		})
		Expect(err).NotTo(HaveOccurred())

		data, err := os.ReadFile(filepath.Join(store.Directory(), "dnsnone", "lima.yaml"))
		Expect(err).NotTo(HaveOccurred())

		var tmpl struct {
			Provision []limactl.Provision `json:"provision"`
		}
		Expect(yaml.Unmarshal(data, &tmpl)).To(Succeed())
		Expect(tmpl.Provision).NotTo(ContainElement(HaveField("Script", Equal(userV2DNSPinScript))))
	})
})
