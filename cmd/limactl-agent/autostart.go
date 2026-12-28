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
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/kardianos/service"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// launchdLabel is the LaunchAgent job name of limactl-agent on macOS.
const launchdLabel = "com.github.cluster-api-provider-lima.agent"

// systemdServiceName is the systemd user unit name of limactl-agent on Linux.
const systemdServiceName = "limactl-agent"

// autostartManager registers limactl-agent with the host service manager
// (launchd on macOS, systemd on Linux) so that it starts at login and is
// restarted on failure.
type autostartManager struct{}

// newAutostartManager returns the host service manager.
func newAutostartManager() autostartManager { return autostartManager{} }

// Install registers the agent with the host service manager and starts it.
func (autostartManager) Install(bin string, args []string, envVars map[string]string) error {
	svc, err := newAgentService(bin, args, envVars)
	if err != nil {
		return err
	}

	path, err := agentServicePath()
	if err != nil {
		return err
	}

	dropRegistration(svc, path)

	if err := svc.Install(); err != nil {
		return err
	}

	return svc.Start()
}

// Uninstall stops, disables and removes the agent registration. It is a
// no-op when the registration is already absent.
func (autostartManager) Uninstall() error {
	path, err := agentServicePath()
	if err != nil {
		return err
	}

	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}

	svc, err := newAgentService("", nil, nil)
	if err != nil {
		return err
	}

	_ = svc.Stop()

	return svc.Uninstall()
}

// daemonFlags holds the limactl-agent command line flags.
type daemonFlags struct {
	listen      string
	limactlPath string
	opTimeout   time.Duration
}

func bindDaemonFlags(fs *pflag.FlagSet, d *daemonFlags) {
	fs.StringVar(&d.listen, "listen", defaultSocketPath(), "Unix domain socket path to listen on")
	fs.StringVar(&d.limactlPath, "limactl", "limactl", "path to limactl")
	fs.DurationVar(&d.opTimeout, "op-timeout", 15*time.Minute, "timeout for a single limactl operation")
}

// defaultSocketPath is the agent socket under the user's home directory.
func defaultSocketPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "agent.sock"
	}

	return filepath.Join(home, "agent.sock")
}

// args renders the daemon flags as command line arguments for the service unit.
func (d *daemonFlags) args() []string {
	return []string{"--listen", d.listen, "--limactl", d.limactlPath, "--op-timeout", d.opTimeout.String()}
}

// resolveBinary locates the named executable on PATH, returning "" when absent.
func resolveBinary(name string) string {
	path, err := exec.LookPath(name)
	if err != nil {
		return ""
	}

	return path
}

// qemuBinary is the qemu system emulator binary name for the host arch.
func qemuBinary() string {
	if runtime.GOARCH == "arm64" {
		return "qemu-system-aarch64"
	}

	return "qemu-system-x86_64"
}

// unitBasePath is the PATH a service unit gets when the unit sets none:
// the launchd default on macOS, a standard system PATH on Linux.
func unitBasePath() string {
	if runtime.GOOS == "darwin" {
		return "/usr/bin:/bin:/usr/sbin:/sbin"
	}

	return "/usr/local/bin:/usr/bin:/bin"
}

// newRootCommand builds the limactl-agent CLI; bare invocation runs the daemon.
func newRootCommand(flags *daemonFlags) *cobra.Command {
	cmd := &cobra.Command{Use: "limactl-agent"}

	prov := &providerOptions{}
	install := &cobra.Command{
		Use:   "install",
		Short: "Register the agent with the host service manager",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			bin, err := os.Executable()
			if err != nil {
				return fmt.Errorf("resolving the agent binary: %w", err)
			}

			if limactlPath := resolveBinary(flags.limactlPath); limactlPath != "" {
				log.Printf("using limactl: %s", limactlPath)
				flags.limactlPath = limactlPath
			} else {
				log.Printf("warning: limactl not found on PATH; the daemon will need --limactl passed manually")
			}

			envVars := map[string]string{}

			if qemuPath := resolveBinary(qemuBinary()); qemuPath != "" {
				log.Printf("using qemu: %s", qemuPath)
				envVars["PATH"] = filepath.Dir(qemuPath) + ":" + unitBasePath()
			} else {
				log.Printf("warning: qemu not found on PATH; qemu VMs will fail to start, install qemu (for example: brew install qemu) or set vmType: vz in your LimaVMTemplate")
			}

			if err := newAutostartManager().Install(bin, flags.args(), envVars); err != nil {
				return err
			}

			if prov.enabled {
				return prov.scaffoldProvider(flags.listen)
			}

			return nil
		},
	}

	uninstall := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove the agent registration from the host service manager",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return newAutostartManager().Uninstall()
		},
	}

	bindDaemonFlags(cmd.Flags(), flags)
	bindDaemonFlags(install.Flags(), flags)
	bindProviderFlags(install, prov)
	cmd.AddCommand(install, uninstall)

	return cmd
}

// agentDaemon is the service.Interface handed to kardianos/service. The agent
// is only registered with the host service manager, never run through the
// library, so the callbacks are never invoked.
type agentDaemon struct{}

// Start satisfies service.Interface.
func (agentDaemon) Start(service.Service) error { return nil }

// Stop satisfies service.Interface.
func (agentDaemon) Stop(service.Service) error { return nil }

// newAgentService builds the host service registration. KeepAlive defaults to
// true so the service restarts on failure; RunAtLoad starts it at login.
func newAgentService(bin string, args []string, envVars map[string]string) (service.Service, error) {
	name := systemdServiceName
	if runtime.GOOS == "darwin" {
		name = launchdLabel
	}

	cfg := &service.Config{
		Name:        name,
		Description: "Host-side agent for cluster-api-provider-lima",
		Executable:  bin,
		Arguments:   args,
		EnvVars:     envVars,
		Option: service.KeyValue{
			"UserService": true,
			"RunAtLoad":   true,
		},
	}

	return service.New(agentDaemon{}, cfg)
}

// agentServicePath returns the path of the service registration file.
func agentServicePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}

	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist"), nil
	}

	return filepath.Join(home, ".config", "systemd", "user", systemdServiceName+".service"), nil
}

// dropRegistration stops and removes an existing service registration,
// tolerating its absence.
func dropRegistration(svc service.Service, path string) {
	if _, err := os.Stat(path); err != nil {
		return
	}

	_ = svc.Stop()
	_ = os.Remove(path)
}
