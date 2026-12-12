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

package loadbalancer

import (
	"testing"

	. "github.com/onsi/gomega"
)

func TestConfig(t *testing.T) {
	g := NewWithT(t)

	testCases := []struct {
		name           string
		data           *ConfigData
		configTemplate string
		expectedConfig string
	}{
		{
			name: "should return default HA proxy config",
			data: &ConfigData{
				BackendControlPlanePort:  "6443",
				FrontendControlPlanePort: "7777",
				BackendServers: map[string]BackendServer{
					"control-plane-0": {
						Address: "1.1.1.1",
						Weight:  99,
					},
				},
			},
			configTemplate: DefaultTemplate,
			expectedConfig: `global
  log /dev/log local0
  log /dev/log local1 notice
  daemon
  maxconn 100000

defaults
  log global
  mode tcp
  option dontlognull
  timeout connect 5000
  timeout client 50000
  timeout server 50000

frontend stats
  mode http
  bind *:8404
  stats enable
  stats uri /stats
  stats refresh 1s
  stats admin if TRUE

frontend control-plane
  bind *:7777
  default_backend kube-apiservers

backend kube-apiservers
  option httpchk GET /healthz
  server control-plane-0 1.1.1.1:6443 weight 99 check check-ssl verify none
`,
		},
		{
			name: "should return a config without backends",
			data: &ConfigData{
				BackendControlPlanePort:  "6443",
				FrontendControlPlanePort: "6443",
			},
			configTemplate: DefaultTemplate,
			expectedConfig: `global
  log /dev/log local0
  log /dev/log local1 notice
  daemon
  maxconn 100000

defaults
  log global
  mode tcp
  option dontlognull
  timeout connect 5000
  timeout client 50000
  timeout server 50000

frontend stats
  mode http
  bind *:8404
  stats enable
  stats uri /stats
  stats refresh 1s
  stats admin if TRUE

frontend control-plane
  bind *:6443
  default_backend kube-apiservers

backend kube-apiservers
  option httpchk GET /healthz
`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(*testing.T) {
			config, err := Config(tc.data, tc.configTemplate)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(config).To(Equal(tc.expectedConfig))
		})
	}
}
