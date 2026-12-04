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

// Package limactl provides a client for the Lima container/VM manager
// (https://lima-vm.io). The provider shells out to the limactl binary,
// similar to how CAPD talks to the Docker daemon.
package limactl

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// DefaultBinary is the default name/path of the limactl binary.
const DefaultBinary = "limactl"

// ErrInstanceNotFound is returned when the requested Lima instance does
// not exist.
var ErrInstanceNotFound = errors.New("lima instance not found")

// Instance is a Lima instance as reported by "limactl list".
type Instance struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	CPUs   int    `json:"cpus"`
	// Memory and Disk are reported by limactl in bytes.
	Memory int64  `json:"memory"`
	Disk   int64  `json:"disk"`
	VmType string `json:"vmType"`
	Arch   string `json:"arch"`
}

// IsRunning reports whether the instance is currently running.
func (i Instance) IsRunning() bool {
	return i.Status == "Running"
}

// StartOptions are the options used to create and start a Lima instance.
type StartOptions struct {
	// Name is the Lima instance name.
	Name string
	// Image is the instance template, file or URL passed to "limactl start".
	Image string
	// CPUs is the number of CPU cores. 0 means "use the template default".
	CPUs int32
	// MemoryGiB is the memory size in GiB. 0 means "use the template default".
	MemoryGiB float32
	// DiskGiB is the disk size in GiB. 0 means "use the template default".
	DiskGiB float32
	// Args are extra arguments passed verbatim to "limactl start".
	Args []string
}

// Client is the interface used by the provider to manage Lima instances.
type Client interface {
	// Version returns the limactl version string.
	Version(ctx context.Context) (string, error)
	// List returns all Lima instances.
	List(ctx context.Context) ([]Instance, error)
	// Get returns a single Lima instance, or ErrInstanceNotFound.
	Get(ctx context.Context, name string) (*Instance, error)
	// Start creates (if needed) and starts a Lima instance. It blocks
	// until the instance is running, like "limactl start".
	Start(ctx context.Context, opts StartOptions) (*Instance, error)
	// Stop stops a running Lima instance.
	Stop(ctx context.Context, name string, force bool) error
	// Delete removes a Lima instance.
	Delete(ctx context.Context, name string, force bool) error
}

// Compile-time check.
var _ Client = &ExecClient{}

// ExecClient is a Client that manages Lima instances by invoking the
// limactl binary.
type ExecClient struct {
	// BinaryPath is the path to the limactl binary. Defaults to
	// "limactl" (looked up in $PATH) when empty.
	BinaryPath string
}

// NewExecClient returns an ExecClient using the default limactl binary.
func NewExecClient() *ExecClient {
	return &ExecClient{BinaryPath: DefaultBinary}
}

// NewExecClientWithPath returns an ExecClient using the given limactl
// binary path.
func NewExecClientWithPath(path string) *ExecClient {
	return &ExecClient{BinaryPath: path}
}

func (c *ExecClient) binary() string {
	if c.BinaryPath == "" {
		return DefaultBinary
	}
	return c.BinaryPath
}

// Version returns the limactl version string.
func (c *ExecClient) Version(ctx context.Context) (string, error) {
	out, err := c.run(ctx, "--version")
	if err != nil {
		return "", fmt.Errorf("failed to get limactl version: %w", err)
	}
	return strings.TrimSpace(out), nil
}

// List returns all Lima instances.
func (c *ExecClient) List(ctx context.Context) ([]Instance, error) {
	out, err := c.run(ctx, "list", "--format", "json")
	if err != nil {
		return nil, fmt.Errorf("failed to list lima instances: %w", err)
	}
	instances, err := parseInstances(out)
	if err != nil {
		return nil, fmt.Errorf("failed to parse limactl output: %w", err)
	}
	return instances, nil
}

// Get returns a single Lima instance by name.
func (c *ExecClient) Get(ctx context.Context, name string) (*Instance, error) {
	instances, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	for i := range instances {
		if instances[i].Name == name {
			return &instances[i], nil
		}
	}
	return nil, fmt.Errorf("%w: %q", ErrInstanceNotFound, name)
}

// Start creates and starts a Lima instance.
func (c *ExecClient) Start(ctx context.Context, opts StartOptions) (*Instance, error) {
	args := []string{"start", "--name", opts.Name}
	if opts.CPUs > 0 {
		args = append(args, "--cpus", fmt.Sprintf("%d", opts.CPUs))
	}
	if opts.MemoryGiB > 0 {
		args = append(args, "--memory", fmt.Sprintf("%g", opts.MemoryGiB))
	}
	if opts.DiskGiB > 0 {
		args = append(args, "--disk", fmt.Sprintf("%g", opts.DiskGiB))
	}
	args = append(args, opts.Args...)
	image := opts.Image
	if image == "" {
		image = "default"
	}
	args = append(args, image)

	if _, err := c.run(ctx, args...); err != nil {
		return nil, fmt.Errorf("failed to start lima instance %q: %w", opts.Name, err)
	}
	instance, err := c.Get(ctx, opts.Name)
	if err != nil {
		return nil, err
	}
	return instance, nil
}

// Stop stops a Lima instance.
func (c *ExecClient) Stop(ctx context.Context, name string, force bool) error {
	args := []string{"stop"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, name)
	if _, err := c.run(ctx, args...); err != nil {
		return fmt.Errorf("failed to stop lima instance %q: %w", name, err)
	}
	return nil
}

// Delete removes a Lima instance.
func (c *ExecClient) Delete(ctx context.Context, name string, force bool) error {
	args := []string{"delete"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, name)
	if _, err := c.run(ctx, args...); err != nil {
		return fmt.Errorf("failed to delete lima instance %q: %w", name, err)
	}
	return nil
}

func (c *ExecClient) run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, c.binary(), args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w (output: %s)",
			c.binary(), strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
