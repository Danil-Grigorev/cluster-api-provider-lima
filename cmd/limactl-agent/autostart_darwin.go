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
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"
)

// launchdLabel identifies the LaunchAgent job of limactl-agent.
const launchdLabel = "com.github.cluster-api-provider-lima.agent"

// launchdPlistTemplate is the LaunchAgent plist rendered by renderPlist.
const launchdPlistTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>{{ .Label }}</string>
	<key>ProgramArguments</key>
	<array>
{{- range .ProgramArguments }}
		<string>{{ . | xmlEscape }}</string>
{{- end }}
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>StandardErrorPath</key>
	<string>{{ .StandardErrorPath | xmlEscape }}</string>
	<key>StandardOutPath</key>
	<string>{{ .StandardOutPath | xmlEscape }}</string>
</dict>
</plist>
`

// plistData carries the values rendered into the LaunchAgent plist.
type plistData struct {
	Label             string
	ProgramArguments  []string
	StandardErrorPath string
	StandardOutPath   string
}

// launchdManager manages the agent as a launchd LaunchAgent.
type launchdManager struct{}

// newAutostartManager returns the launchd based manager.
func newAutostartManager() autostartManager { return launchdManager{} }

// Install writes the LaunchAgent plist, then enables and bootstraps the job.
func (launchdManager) Install(bin string, args []string) error {
	plistPath, stdoutPath, stderrPath, err := launchdPaths()
	if err != nil {
		return err
	}

	plist, err := renderPlist(bin, args, stdoutPath, stderrPath)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(stdoutPath), 0o755); err != nil {
		return err
	}

	if err := os.WriteFile(plistPath, []byte(plist), 0o644); err != nil {
		return err
	}

	// Re-install over a running registration: drop the old job first.
	_ = runLaunchctl("bootout", launchdService())

	if err := runLaunchctl("enable", launchdService()); err != nil {
		return err
	}

	return runLaunchctl("bootstrap", launchdDomain(), plistPath)
}

// Uninstall boots the job out, then removes the LaunchAgent plist.
func (launchdManager) Uninstall() error {
	err := runLaunchctl("bootout", launchdService())
	if err != nil && !launchdJobAbsent(err) {
		return err
	}

	plistPath, _, _, err := launchdPaths()
	if err != nil {
		return err
	}

	if err := os.Remove(plistPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	return nil
}

// renderPlist renders the LaunchAgent plist for the given program.
func renderPlist(bin string, args []string, stdoutPath, stderrPath string) (string, error) {
	tmpl, err := template.New("plist").Funcs(template.FuncMap{"xmlEscape": xmlEscape}).Parse(launchdPlistTemplate)
	if err != nil {
		return "", err
	}

	data := plistData{
		Label:             launchdLabel,
		ProgramArguments:  append([]string{bin}, args...),
		StandardErrorPath: stderrPath,
		StandardOutPath:   stdoutPath,
	}

	var out strings.Builder
	if err := tmpl.Execute(&out, data); err != nil {
		return "", err
	}

	return out.String(), nil
}

// launchdDomain returns the launchctl domain of the current user.
func launchdDomain() string {
	return fmt.Sprintf("gui/%d", os.Getuid())
}

// launchdService returns the launchctl service target of the LaunchAgent.
func launchdService() string {
	return launchdDomain() + "/" + launchdLabel
}

// launchdPaths returns the plist and log paths of the LaunchAgent.
func launchdPaths() (plistPath, stdoutPath, stderrPath string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", "", err
	}

	base := filepath.Join(home, "Library")

	return filepath.Join(base, "LaunchAgents", launchdLabel+".plist"),
		filepath.Join(base, "Logs", "limactl-agent.out.log"),
		filepath.Join(base, "Logs", "limactl-agent.err.log"),
		nil
}

// runLaunchctl runs launchctl and reports its output on failure.
func runLaunchctl(args ...string) error {
	out, err := exec.CommandContext(context.Background(), "launchctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}

	return nil
}

// launchdJobAbsent reports whether the error indicates that the job is not loaded.
func launchdJobAbsent(err error) bool {
	msg := err.Error()

	return strings.Contains(msg, "Could not find service") || strings.Contains(msg, "No such process")
}

// xmlEscape escapes text for inclusion in an XML document.
func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	return r.Replace(s)
}
