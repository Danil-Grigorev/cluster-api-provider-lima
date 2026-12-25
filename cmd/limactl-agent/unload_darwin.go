//go:build darwin

package main

import (
	"context"
	"os"
	"os/exec"
	"strconv"

	"github.com/lima-vm/lima/v2/pkg/autostart/launchd"
)

// unloadAutoStartJob boots the autostart job out of launchd. Disabling and
// removing the plist leaves a loaded KeepAlive job running, which keeps
// respawning limactl and recreating the instance directory.
func unloadAutoStartJob(ctx context.Context, name string) {
	target := "gui/" + strconv.Itoa(os.Getuid()) + "/" + launchd.ServiceNameFrom(name)
	_ = exec.CommandContext(ctx, "launchctl", "bootout", target).Run()
}
