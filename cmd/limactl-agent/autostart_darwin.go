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
	"context"
	_ "embed"
	"errors"
	"os"
	"path/filepath"

	"github.com/kardianos/service"
)

// launchdLabel identifies the LaunchAgent job of limactl-agent.
const launchdLabel = "com.github.cluster-api-provider-lima.agent"

// launchdConfig is the LaunchAgent plist template rendered by kardianos/service.
//
//go:embed templates/plist.tmpl
var launchdConfig string

// launchdManager manages the agent as a launchd LaunchAgent.
type launchdManager struct{}

// newAutostartManager returns the launchd based manager.
func newAutostartManager() autostartManager { return launchdManager{} }

// Install writes the LaunchAgent plist, then loads and starts the job.
func (launchdManager) Install(_ context.Context, bin string, args []string) error {
	svc, err := newAgentService(bin, args)
	if err != nil {
		return err
	}

	plistPath, _, err := launchdPaths()
	if err != nil {
		return err
	}

	// Re-install over a running registration: drop the old job first.
	dropRegistration(svc, plistPath)

	if err := svc.Install(); err != nil {
		return err
	}

	return svc.Start()
}

// Uninstall unloads the job, then removes the LaunchAgent plist.
func (launchdManager) Uninstall(_ context.Context) error {
	plistPath, _, err := launchdPaths()
	if err != nil {
		return err
	}

	if _, err := os.Stat(plistPath); errors.Is(err, os.ErrNotExist) {
		return nil
	}

	svc, err := newAgentService("", nil)
	if err != nil {
		return err
	}

	return svc.Uninstall()
}

// newAgentService builds the LaunchAgent service registration.
func newAgentService(bin string, args []string) (service.Service, error) {
	_, logDir, err := launchdPaths()
	if err != nil {
		return nil, err
	}

	cfg := &service.Config{
		Name:       launchdLabel,
		Executable: bin,
		Arguments:  args,
		Option: service.KeyValue{
			"UserService":   true,
			"LogDirectory":  logDir,
			"LaunchdConfig": launchdConfig,
		},
	}

	return service.New(agentDaemon{}, cfg)
}

// launchdPaths returns the plist path and log directory of the LaunchAgent.
func launchdPaths() (plistPath, logDir string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", err
	}

	base := filepath.Join(home, "Library")

	return filepath.Join(base, "LaunchAgents", launchdLabel+".plist"),
		filepath.Join(base, "Logs"),
		nil
}
