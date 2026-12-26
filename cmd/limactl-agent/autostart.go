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
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// autostartManager registers limactl-agent with the host service manager so
// that it starts at login and is restarted on failure.
type autostartManager interface {
	// Install registers the agent with the host service manager and starts it.
	Install(ctx context.Context, bin string, args []string) error
	// Uninstall stops, disables and removes the agent registration.
	Uninstall(ctx context.Context) error
}

// daemonFlags holds the limactl-agent command line flags.
type daemonFlags struct {
	// listen defaults to 0.0.0.0, exposing the unauthenticated API on all interfaces.
	listen      string
	limactlPath string
	opTimeout   time.Duration
}

func bindDaemonFlags(fs *pflag.FlagSet, d *daemonFlags) {
	fs.StringVar(&d.listen, "listen", "0.0.0.0:9785", "TCP address to listen on")
	fs.StringVar(&d.limactlPath, "limactl", "limactl", "path to limactl")
	fs.DurationVar(&d.opTimeout, "op-timeout", 15*time.Minute, "timeout for a single limactl operation")
}

// args renders the daemon flags as command line arguments for the service unit.
func (d *daemonFlags) args() []string {
	return []string{"--listen", d.listen, "--limactl", d.limactlPath, "--op-timeout", d.opTimeout.String()}
}

// newRootCommand builds the limactl-agent CLI; bare invocation runs the daemon.
func newRootCommand(flags *daemonFlags) *cobra.Command {
	cmd := &cobra.Command{Use: "limactl-agent"}

	install := &cobra.Command{
		Use:   "install",
		Short: "Register the agent with the host service manager",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			bin, err := os.Executable()
			if err != nil {
				return fmt.Errorf("resolving the agent binary: %w", err)
			}

			return newAutostartManager().Install(commandContext(cmd), bin, flags.args())
		},
	}

	uninstall := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove the agent registration from the host service manager",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return newAutostartManager().Uninstall(commandContext(cmd))
		},
	}

	bindDaemonFlags(cmd.Flags(), flags)
	bindDaemonFlags(install.Flags(), flags)
	cmd.AddCommand(install, uninstall)

	return cmd
}

// commandContext returns the command's context, or Background when unset.
func commandContext(cmd *cobra.Command) context.Context {
	if ctx := cmd.Context(); ctx != nil {
		return ctx
	}

	return context.Background()
}
