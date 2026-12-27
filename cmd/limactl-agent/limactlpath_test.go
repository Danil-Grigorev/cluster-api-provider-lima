package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

func TestQemuSystemBinary(t *testing.T) {
	got := qemuSystemBinary()
	if runtime.GOARCH == "arm64" && got != "qemu-system-aarch64" {
		t.Errorf("qemuSystemBinary() = %q, want qemu-system-aarch64", got)
	}
	if runtime.GOARCH != "arm64" && got != "qemu-system-x86_64" {
		t.Errorf("qemuSystemBinary() = %q, want qemu-system-x86_64", got)
	}
}

func TestResolveQemuPathOnPath(t *testing.T) {
	dir := t.TempDir()
	writeFakeBin(t, dir, qemuSystemBinary())
	t.Setenv("PATH", dir)

	if got := resolveQemuPath(nil); got != filepath.Join(dir, qemuSystemBinary()) {
		t.Errorf("resolveQemuPath = %q, want the PATH hit", got)
	}
}

func TestResolveQemuPathFallbackDirs(t *testing.T) {
	t.Setenv("PATH", "")

	fallback := t.TempDir()
	want := writeFakeBin(t, fallback, qemuSystemBinary())

	if got := resolveQemuPath([]string{filepath.Join(fallback, "missing"), fallback}); got != want {
		t.Errorf("resolveQemuPath = %q, want %q", got, want)
	}
}

func TestResolveQemuPathNotFound(t *testing.T) {
	t.Setenv("PATH", "")

	if got := resolveQemuPath([]string{t.TempDir()}); got != "" {
		t.Errorf("resolveQemuPath = %q, want empty", got)
	}
}

func TestQemuEnvVarsPrependsPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", "/usr/bin")

	got := qemuEnvVars(filepath.Join(dir, "bin", qemuSystemBinary()))
	if want := filepath.Join(dir, "bin") + ":/usr/bin"; got["PATH"] != want {
		t.Errorf("qemuEnvVars PATH = %q, want %q", got["PATH"], want)
	}
}

func TestQemuEnvVarsEmptyBasePath(t *testing.T) {
	t.Setenv("PATH", "")

	got := qemuEnvVars("/opt/homebrew/bin/" + qemuSystemBinary())
	if want := "/opt/homebrew/bin:/usr/bin:/bin"; got["PATH"] != want {
		t.Errorf("qemuEnvVars PATH = %q, want %q", got["PATH"], want)
	}
}

func TestQemuServiceEnvOnPath(t *testing.T) {
	dir := t.TempDir()
	writeFakeBin(t, dir, qemuSystemBinary())
	t.Setenv("PATH", dir)

	got, err := qemuServiceEnv(nil)
	if err != nil {
		t.Fatalf("qemuServiceEnv error = %v", err)
	}

	if want := dir + ":" + dir; got["PATH"] != want {
		t.Errorf("qemuServiceEnv PATH = %q, want %q", got["PATH"], want)
	}
}

func TestQemuServiceEnvNotFound(t *testing.T) {
	t.Setenv("PATH", "")

	_, err := qemuServiceEnv([]string{t.TempDir()})
	if err == nil {
		t.Fatal("qemuServiceEnv = nil error, want a lookup failure")
	}

	if !strings.Contains(err.Error(), "vz") {
		t.Errorf("qemuServiceEnv error = %q, want it to mention vz", err)
	}
}
