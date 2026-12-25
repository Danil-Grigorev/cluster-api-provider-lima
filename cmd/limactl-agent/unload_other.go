//go:build !darwin

package main

import "context"

// unloadAutoStartJob is a no-op off darwin, where launchd does not run.
func unloadAutoStartJob(_ context.Context, _ string) {}
