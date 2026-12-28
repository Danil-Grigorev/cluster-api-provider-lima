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

func TestResolveBinaryExplicit(t *testing.T) {
	dir := t.TempDir()
	want := writeFakeBin(t, dir, "my-limactl")

	if got := resolveBinary(want); got != want {
		t.Errorf("resolveBinary(%q) = %q, want %q", want, got, want)
	}

	missing := filepath.Join(dir, "no-such-limactl")
	if got := resolveBinary(missing); got != "" {
		t.Errorf("resolveBinary(%q) = %q, want empty", missing, got)
	}
}

func TestResolveBinaryDefaultUsesPath(t *testing.T) {
	dir := t.TempDir()
	want := writeFakeBin(t, dir, "limactl")
	t.Setenv("PATH", dir)

	if got := resolveBinary("limactl"); got != want {
		t.Errorf("resolveBinary(%q) = %q, want %q", "limactl", got, want)
	}
}

func TestResolveBinaryDefaultNotFound(t *testing.T) {
	t.Setenv("PATH", "")

	if got := resolveBinary("limactl"); got != "" {
		t.Errorf("resolveBinary(\"limactl\") = %q, want empty", got)
	}
}

func TestResolveQemuBinaryOnPath(t *testing.T) {
	name := "qemu-system-x86_64"
	if runtime.GOARCH == "arm64" {
		name = "qemu-system-aarch64"
	}

	dir := t.TempDir()
	want := writeFakeBin(t, dir, name)
	t.Setenv("PATH", dir)

	if got := resolveBinary(qemuBinary()); got != want {
		t.Errorf("resolveBinary(qemuBinary()) = %q, want %q", got, want)
	}
}

func TestResolveQemuBinaryNotFound(t *testing.T) {
	t.Setenv("PATH", "")

	if got := resolveBinary(qemuBinary()); got != "" {
		t.Errorf("resolveBinary(qemuBinary()) = %q, want empty", got)
	}
}
