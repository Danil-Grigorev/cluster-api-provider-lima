//go:build linux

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
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/kardianos/service"
)

// systemdServiceName is the systemd user unit of limactl-agent.
const systemdServiceName = "limactl-agent"

// systemdUnitTemplate is the systemd user unit template rendered by
// kardianos/service.
//
//go:embed templates/systemd-unit.tmpl
var systemdUnitTemplate string

// systemdManager manages the agent as a systemd user service.
type systemdManager struct{}

// newAutostartManager returns the systemd based manager.
func newAutostartManager() autostartManager { return systemdManager{} }

// Install writes the systemd user unit, then enables and starts it.
func (systemdManager) Install(_ context.Context, bin string, args []string) error {
	svc, err := newAgentService(bin, args)
	if err != nil {
		return err
	}

	unitPath, err := systemdUnitPath()
	if err != nil {
		return err
	}

	// Re-install over a running registration: drop the old unit first.
	dropRegistration(svc, unitPath)

	if err := svc.Install(); err != nil {
		return err
	}

	return svc.Start()
}

// Uninstall stops, disables and removes the systemd user unit.
func (systemdManager) Uninstall(_ context.Context) error {
	unitPath, err := systemdUnitPath()
	if err != nil {
		return err
	}

	if _, err := os.Stat(unitPath); errors.Is(err, os.ErrNotExist) {
		return nil
	}

	svc, err := newAgentService("", nil)
	if err != nil {
		return err
	}

	_ = svc.Stop()

	return svc.Uninstall()
}

// newAgentService builds the systemd user service registration.
func newAgentService(bin string, args []string) (service.Service, error) {
	cfg := &service.Config{
		Name:        systemdServiceName,
		Description: "Host-side agent for cluster-api-provider-lima",
		Executable:  bin,
		Arguments:   unitArgs(args),
		Option: service.KeyValue{
			"UserService":   true,
			"SystemdScript": systemdUnitTemplate,
		},
	}

	return service.New(agentDaemon{}, cfg)
}

// unitArgs quotes the daemon flags for the systemd ExecStart line.
func unitArgs(args []string) []string {
	quoted := []string{}

	for _, arg := range args {
		if strings.ContainsAny(arg, " \t\"") {
			arg = `"` + strings.ReplaceAll(arg, `"`, `\"`) + `"`
		}

		quoted = append(quoted, arg)
	}

	return quoted
}

// systemdUnitPath returns the path of the systemd user unit.
func systemdUnitPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(home, ".config", "systemd", "user", systemdServiceName+".service"), nil
}
