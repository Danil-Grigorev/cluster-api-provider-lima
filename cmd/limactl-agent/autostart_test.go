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
	"flag"
	"slices"
	"testing"
	"time"
)

// update controls whether the golden tests rewrite their golden files.
var update = flag.Bool("update", false, "update golden files")

func TestDaemonFlagsArgs(t *testing.T) {
	flags := &daemonFlags{listen: "127.0.0.1:9785", limactlPath: "limactl", opTimeout: 15 * time.Minute}

	want := []string{"--listen", "127.0.0.1:9785", "--limactl", "limactl", "--op-timeout", "15m0s"}

	if got := flags.args(); !slices.Equal(got, want) {
		t.Errorf("args() = %v, want %v", got, want)
	}
}
