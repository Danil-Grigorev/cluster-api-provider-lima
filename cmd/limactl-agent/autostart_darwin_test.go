//go:build darwin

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
	"os"
	"path/filepath"
	"testing"
)

func TestRenderPlist(t *testing.T) {
	got, err := renderPlist("/usr/local/bin/limactl-agent",
		[]string{"--listen", "127.0.0.1:9785", "--limactl", "limactl", "--op-timeout", "15m0s"},
		"/Users/alice/Library/Logs/limactl-agent.out.log",
		"/Users/alice/Library/Logs/limactl-agent.err.log")
	if err != nil {
		t.Fatal(err)
	}

	golden := filepath.Join("testdata", "limactl-agent.plist.golden")

	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}

	if got != string(want) {
		t.Errorf("plist does not match %s:\n%s", golden, got)
	}
}
