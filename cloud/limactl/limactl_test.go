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

	"github.com/lima-vm/lima/v2/pkg/limatype"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestLimactl(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "limactl suite")
}

var _ = Describe("IsRunning", func() {
	It("reports a Running instance as running", func() {
		Expect(IsRunning(&limatype.Instance{Status: limatype.StatusRunning})).To(BeTrue(), "an instance with status %q must report IsRunning", limatype.StatusRunning)
	})

	It("reports a Stopped instance as not running", func() {
		Expect(IsRunning(&limatype.Instance{Status: limatype.StatusStopped})).To(BeFalse(), "an instance with status %q must not report IsRunning", limatype.StatusStopped)
	})

	It("reports a nil instance as not running", func() {
		Expect(IsRunning(nil)).To(BeFalse(), "a nil instance must not report IsRunning")
	})
})

var _ = Describe("OperationInProgress", func() {
	It("reports an in-flight operation as in progress", func() {
		st := InstanceStatus{Operation: &Operation{Action: "start", State: OperationRunning}}
		Expect(st.OperationInProgress()).To(BeTrue())
	})

	It("reports a settled operation as not in progress", func() {
		st := InstanceStatus{Operation: &Operation{Action: "start", State: OperationSucceeded}}
		Expect(st.OperationInProgress()).To(BeFalse())
	})

	It("reports a missing operation as not in progress", func() {
		Expect(InstanceStatus{}.OperationInProgress()).To(BeFalse())
	})
})
