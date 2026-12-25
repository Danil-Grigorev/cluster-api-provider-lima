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
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// systemdUnitName is the systemd user unit of limactl-agent.
const systemdUnitName = "limactl-agent.service"

// systemdUnitTemplate is the systemd user unit rendered on install.
const systemdUnitTemplate = `[Unit]
Description=Host-side agent for cluster-api-provider-lima

[Service]
ExecStart=%s
Restart=on-failure

[Install]
WantedBy=default.target
`

// systemdManager manages the agent as a systemd user service.
type systemdManager struct{}

// newAutostartManager returns the systemd based manager.
func newAutostartManager() autostartManager { return systemdManager{} }

// Install writes the systemd user unit, then reloads, enables and starts it.
func (systemdManager) Install(bin string, args []string) error {
	unitPath, err := systemdUnitPath()
	if err != nil {
		return err
	}

	unit := renderUnit(bin, args)

	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		return err
	}

	if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
		return err
	}

	if err := runSystemctl("daemon-reload"); err != nil {
		return err
	}

	return runSystemctl("enable", "--now", systemdUnitName)
}

// Uninstall stops, disables and removes the systemd user unit.
func (systemdManager) Uninstall() error {
	_ = runSystemctl("stop", systemdUnitName)
	_ = runSystemctl("disable", systemdUnitName)

	unitPath, err := systemdUnitPath()
	if err != nil {
		return err
	}

	if err := os.Remove(unitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	return runSystemctl("daemon-reload")
}

// execStart renders the ExecStart value from the binary and its arguments.
func execStart(bin string, args []string) string {
	tokens := append([]string{bin}, args...)
	quoted := []string{}

	for _, token := range tokens {
		if strings.ContainsAny(token, " \t\"") {
			token = `"` + strings.ReplaceAll(token, `"`, `\"`) + `"`
		}

		quoted = append(quoted, token)
	}

	return strings.Join(quoted, " ")
}

// renderUnit renders the systemd user unit for the given program.
func renderUnit(bin string, args []string) string {
	return fmt.Sprintf(systemdUnitTemplate, execStart(bin, args))
}

// systemdUnitPath returns the path of the systemd user unit.
func systemdUnitPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(home, ".config", "systemd", "user", systemdUnitName), nil
}

// runSystemctl runs systemctl --user and reports its output on failure.
func runSystemctl(args ...string) error {
	cmd := exec.CommandContext(context.Background(), "systemctl", append([]string{"--user"}, args...)...)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}

	return nil
}
