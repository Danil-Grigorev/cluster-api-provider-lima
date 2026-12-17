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

// Package loadbalancer contains loadbalancer related constants and
// configuration.
package loadbalancer

import (
	"bytes"
	"net"
	"text/template"
)

// ConfigData is supplied to the loadbalancer config template.
type ConfigData struct {
	FrontendControlPlanePort string
	BackendControlPlanePort  string
	BackendServers           map[string]BackendServer
}

// BackendServer defines a loadbalancer backend.
type BackendServer struct {
	Address string
	Weight  int
}

// DefaultTemplate is the loadbalancer config template.
const DefaultTemplate = `global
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
  bind *:{{ .FrontendControlPlanePort }}
  default_backend kube-apiservers

backend kube-apiservers
  option httpchk GET /healthz
{{- range $server, $backend := .BackendServers}}
  server {{ $server }} {{ JoinHostPort $backend.Address $.BackendControlPlanePort }} weight {{ $backend.Weight }} check check-ssl verify none
{{- end}}
`

// Config generates the loadbalancer config from the ConfigTemplate and ConfigData.
func Config(data *ConfigData, configTemplate string) (config string, err error) {
	t, err := template.New("loadbalancer-config").Funcs(template.FuncMap{
		"JoinHostPort": net.JoinHostPort,
	}).Parse(configTemplate)
	if err != nil {
		return "", err
	}
	// execute the template
	var buff bytes.Buffer

	err = t.Execute(&buff, data)
	if err != nil {
		return "", err
	}

	return buff.String(), nil
}
