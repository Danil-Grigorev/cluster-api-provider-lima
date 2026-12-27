package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func writeFakeBin(t *testing.T, dir, name string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestResolveLimactlPathExplicit(t *testing.T) {
	dir := t.TempDir()
	want := writeFakeBin(t, dir, "my-limactl")

	if got := resolveLimactlPath(want); got != want {
		t.Errorf("resolveLimactlPath(%q) = %q, want %q", want, got, want)
	}

	missing := filepath.Join(dir, "no-such-limactl")
	if got := resolveLimactlPath(missing); got != "" {
		t.Errorf("resolveLimactlPath(%q) = %q, want empty", missing, got)
	}
}

func TestResolveLimactlPathDefaultUsesPath(t *testing.T) {
	dir := t.TempDir()
	want := writeFakeBin(t, dir, "limactl")
	t.Setenv("PATH", dir)

	if got := resolveLimactlPath("limactl"); got != want {
		t.Errorf("resolveLimactlPath(%q) = %q, want %q", "limactl", got, want)
	}
}

func TestResolveLimactlPathDefaultNotFound(t *testing.T) {
	t.Setenv("PATH", "")

	if got := resolveLimactlPath("limactl"); got != "" {
		t.Errorf("resolveLimactlPath(\"limactl\") = %q, want empty", got)
	}
}

func TestResolveQemuPathOnPath(t *testing.T) {
	name := "qemu-system-x86_64"
	if runtime.GOARCH == "arm64" {
		name = "qemu-system-aarch64"
	}

	dir := t.TempDir()
	want := writeFakeBin(t, dir, name)
	t.Setenv("PATH", dir)

	if got := resolveQemuPath(); got != want {
		t.Errorf("resolveQemuPath = %q, want %q", got, want)
	}
}

func TestResolveQemuPathNotFound(t *testing.T) {
	t.Setenv("PATH", "")

	if got := resolveQemuPath(); got != "" {
		t.Errorf("resolveQemuPath = %q, want empty", got)
	}
}
