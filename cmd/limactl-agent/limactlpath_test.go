package main

import (
	"os"
	"path/filepath"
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

	got, err := resolveLimactlPath(want)
	if err != nil {
		t.Fatalf("resolveLimactlPath(%q) error = %v", want, err)
	}

	if got != want {
		t.Errorf("resolveLimactlPath(%q) = %q, want %q", want, got, want)
	}

	missing := filepath.Join(dir, "no-such-limactl")
	if _, err := resolveLimactlPath(missing); err == nil {
		t.Errorf("resolveLimactlPath(%q) = nil error, want a lookup failure", missing)
	}
}

func TestResolveLimactlPathDefaultUsesPath(t *testing.T) {
	dir := t.TempDir()
	want := writeFakeBin(t, dir, "limactl")
	t.Setenv("PATH", dir)

	got, err := resolveLimactlPath("limactl")
	if err != nil {
		t.Fatalf("resolveLimactlPath(%q) error = %v", "limactl", err)
	}

	if got != want {
		t.Errorf("resolveLimactlPath(%q) = %q, want %q", "limactl", got, want)
	}
}

func TestResolveLimactlPathDefaultNotFound(t *testing.T) {
	t.Setenv("PATH", "")

	_, err := resolveLimactlPath("limactl")
	if err == nil {
		t.Fatal("resolveLimactlPath(\"limactl\") = nil error, want a lookup failure")
	}

	if !strings.Contains(err.Error(), "--limactl") {
		t.Errorf("resolveLimactlPath(\"limactl\") error = %q, want it to mention --limactl", err)
	}
}
