// limactl-agent bootstraps and tears down the agent VM: the dedicated
// Lima VM in which lima-agent runs.
//
// Subcommands:
//
//	start    create and start the agent VM from the embedded template,
//	         deliver the lima-agent binary into it, and write the single
//	         host /etc/hosts entry pointing at its static address.
//	stop     stop the agent VM.
//	delete   delete the agent VM; its /etc/hosts entry is removed
//	         independently.
//
// After bootstrap the agent VM is self-managing: it auto-starts with the
// host, is a singleton, and the agent inside it does everything.
package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/lima-vm/lima/v2/pkg/autostart"
	"github.com/lima-vm/lima/v2/pkg/instance"
	"github.com/lima-vm/lima/v2/pkg/limatmpl"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/dirnames"
	"github.com/lima-vm/lima/v2/pkg/networks"
	"github.com/lima-vm/lima/v2/pkg/store"
	"github.com/lima-vm/lima/v2/pkg/usrlocal"

	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

// agentVMTemplate is the published Lima template of the agent VM.
//
//go:embed template/lima-agent.yaml
var agentVMTemplate string

// hostsEntryScript is the helper that manages the host /etc/hosts entry.
//
//go:embed scripts/hosts-entry.sh
var hostsEntryScript string

// hostsSudoers is the sudoers rule granting the helper passwordless
// permission to edit /etc/hosts.
//
//go:embed scripts/lima-agent-hosts.sudoers
var hostsSudoers string

const (
	// hostKeyName is the SSH key pair the agent uses to reach the host's
	// limactl, kept under ~/.ssh.
	hostKeyName = "lima-agent-host"
	// guestKeyName is the key's name inside the agent VM.
	guestKeyName = "lima-agent-host"
	// hostSSHTarget is Lima's guest-to-host address.
	hostSSHTarget = "host.lima.internal"
)

type startOptions struct {
	name        string
	agentBinary string
	timeout     time.Duration
}

func main() {
	log.SetFlags(0)

	if len(os.Args) < 2 || !isCommand(os.Args[1]) {
		usage()
		os.Exit(2)
	}

	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

// run dispatches the subcommand with a signal-bound context.
func run(args []string) error {
	ctx, cancel := signalContext()
	defer cancel()

	switch args[0] {
	case "start":
		return runStart(ctx, parseStartFlags(args))
	case "stop":
		return runStop(ctx, parseNameFlags(args))
	case "delete":
		return runDelete(ctx, parseNameFlags(args))
	}

	return nil
}

// isCommand reports whether name is a known subcommand.
func isCommand(name string) bool {
	return name == "start" || name == "stop" || name == "delete"
}

func usage() {
	fmt.Fprint(os.Stderr, `usage: limactl-agent <command> [flags]

commands:
  start    bootstrap the agent VM (create, start, deliver, hosts entry)
  stop     stop the agent VM
  delete   delete the agent VM and its host artifacts
`)
}

func parseStartFlags(args []string) startOptions {
	opts := startOptions{}

	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	fs.StringVar(&opts.name, "name", limactl.AgentVMName, "agent VM instance name")
	fs.StringVar(&opts.agentBinary, "agent-binary", "", "path to the lima-agent binary to deliver (default: next to this binary, or PATH)")
	fs.DurationVar(&opts.timeout, "timeout", 15*time.Minute, "timeout for the limactl operations")
	_ = fs.Parse(args)

	return opts
}

func parseNameFlags(args []string) string {
	fs := flag.NewFlagSet("limactl-agent", flag.ContinueOnError)

	name := fs.String("name", limactl.AgentVMName, "agent VM instance name")
	_ = fs.Parse(args)

	return *name
}

func runStart(ctx context.Context, opts startOptions) error {
	limactlPath, err := exec.LookPath("limactl")
	if err != nil {
		return fmt.Errorf("limactl not found: %w", err)
	}

	agentBinary, err := resolveAgentBinary(opts.agentBinary)
	if err != nil {
		return err
	}

	opts.agentBinary = agentBinary

	// Lima resolves templates and the guest agent relative to the running
	// executable; point its resolution at limactl's installation.
	usrlocal.ExecutableViaArgs0 = func() (string, error) { return limactlPath, nil }

	if err := ensureHostSSH(ctx); err != nil {
		return err
	}

	keyPath, err := ensureHostKey(ctx)
	if err != nil {
		return err
	}

	inst, err := store.Inspect(ctx, opts.name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		unloadAutoStartJob(ctx, opts.name)

		if err := removeStaleInstanceDir(opts.name); err != nil {
			return err
		}

		if err := ensureSharedNetwork(); err != nil {
			return err
		}

		inst, err = createAgentVM(ctx, opts.name)
		if err != nil {
			return err
		}

		log.Printf("created the agent VM %q", opts.name)
	case err != nil:
		return err
	}

	if err := registerAutoStart(ctx, limactlPath, inst); err != nil {
		return err
	}

	if !limactl.IsRunning(inst) {
		if err := runLimactl(ctx, limactlPath, "start", "--timeout="+opts.timeout.String(), opts.name); err != nil {
			return err
		}
	}

	if err := deliverAgent(ctx, limactlPath, opts, keyPath); err != nil {
		return err
	}

	if err := ensureHostsEntry(ctx); err != nil {
		return err
	}

	if err := waitForAgent(ctx); err != nil {
		return err
	}

	log.Printf("the agent VM is up; the controller endpoint is %s", limactl.AgentEndpoint())

	return nil
}

func runStop(ctx context.Context, name string) error {
	limactlPath, err := exec.LookPath("limactl")
	if err != nil {
		return fmt.Errorf("limactl not found: %w", err)
	}

	inst, err := store.Inspect(ctx, name)
	if errors.Is(err, os.ErrNotExist) {
		log.Printf("the agent VM %q does not exist", name)

		return nil
	}

	if err != nil {
		return err
	}

	if !limactl.IsRunning(inst) {
		log.Printf("the agent VM %q is not running", name)

		return nil
	}

	if err := runLimactl(ctx, limactlPath, "stop", name); err != nil {
		return err
	}

	log.Printf("stopped the agent VM %q", name)

	return nil
}

func runDelete(ctx context.Context, name string) error {
	unloadAutoStartJob(ctx, name)

	inst, err := store.Inspect(ctx, name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		log.Printf("the agent VM %q does not exist", name)

		if err := removeStaleInstanceDir(name); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		if err := autostart.UnregisterFromStartAtLogin(ctx, inst); err != nil && !errors.Is(err, autostart.ErrNotSupported) {
			return fmt.Errorf("failed to unregister the agent VM from auto-start: %w", err)
		}

		if err := instance.Delete(ctx, inst, true); err != nil {
			return err
		}

		log.Printf("deleted the agent VM %q", name)
	}

	// The hosts entry is the only host artifact and is removed independently.
	if _, err := os.Stat(limactl.AgentHostsHelper); err == nil {
		if err := runSudo(ctx, limactl.AgentHostsHelper, "unset", limactl.AgentHostname); err != nil {
			log.Printf("failed to remove the /etc/hosts entry: %v", err)
		}
	}

	return nil
}

// createAgentVM materializes the agent VM from the embedded template.
func createAgentVM(ctx context.Context, name string) (*limatype.Instance, error) {
	tmpl := &limatmpl.Template{Name: name, Locator: "-", Bytes: []byte(agentVMTemplate)}
	if err := tmpl.Embed(ctx, true, true); err != nil {
		return nil, err
	}

	return instance.Create(ctx, name, tmpl.Bytes, false)
}

// removeStaleInstanceDir removes a leftover instance directory that has no
// lima.yaml, which would otherwise make instance.Create fail.
func removeStaleInstanceDir(name string) error {
	instDir, err := dirnames.InstanceDir(name)
	if err != nil {
		return err
	}

	if _, err := os.Stat(instDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}

		return err
	}

	return os.RemoveAll(instDir)
}

// registerAutoStart makes the agent VM start at host login. It registers
// through limactl: the entry runs the registering binary, which must be limactl.
func registerAutoStart(ctx context.Context, limactlPath string, inst *limatype.Instance) error {
	if _, err := autostart.IsRegistered(ctx, inst); err != nil {
		if errors.Is(err, autostart.ErrNotSupported) {
			log.Printf("auto-start is not supported on %s; the agent VM will not start at boot", runtime.GOOS)

			return nil
		}

		return err
	}

	if err := runLimactl(ctx, limactlPath, "autostart", "enable", inst.Name); err != nil {
		return fmt.Errorf("failed to register the agent VM for auto-start: %w", err)
	}

	log.Printf("registered the agent VM %q for auto-start", inst.Name)

	return nil
}

// deliverAgent copies the lima-agent binary into the agent VM, enables its
// service, and provisions the guest-to-host SSH path the agent relies on.
func deliverAgent(ctx context.Context, limactlPath string, opts startOptions, keyPath string) error {
	if err := runLimactl(ctx, limactlPath, "copy", opts.agentBinary, opts.name+":/tmp/lima-agent"); err != nil {
		return err
	}

	if err := runLimactl(ctx, limactlPath, "shell", opts.name, "--",
		"sudo", "install", "-m", "0755", "/tmp/lima-agent", "/usr/local/bin/lima-agent"); err != nil {
		return err
	}

	if err := runLimactl(ctx, limactlPath, "shell", opts.name, "--",
		"sudo", "systemctl", "enable", "--now", "lima-agent.service"); err != nil {
		return err
	}

	if err := runLimactl(ctx, limactlPath, "copy", keyPath, opts.name+":/tmp/"+guestKeyName+"-key"); err != nil {
		return err
	}

	if err := setupGuestSSH(ctx, limactlPath, opts.name); err != nil {
		return err
	}

	// The agent drives the host's limactl over this path; prove it works
	// before handing over.
	return runLimactl(ctx, limactlPath, "shell", opts.name, "--",
		"ssh", "-o", "BatchMode=yes", hostSSHTarget, limactlPath, "--version")
}

// setupGuestSSH places the host key and the SSH config inside the agent VM.
// The config is dedicated: the agent VM makes no other outbound SSH.
func setupGuestSSH(ctx context.Context, limactlPath, name string) error {
	hostUser, err := user.Current()
	if err != nil {
		return err
	}

	script := fmt.Sprintf(`set -eu
umask 077
mkdir -p ~/.ssh
install -m 600 /tmp/%s-key ~/.ssh/%s
rm -f /tmp/%s-key
cat > ~/.ssh/config <<'EOF'
Host %s
    User %s
    IdentityFile ~/.ssh/%s
    StrictHostKeyChecking accept-new
EOF
chmod 600 ~/.ssh/config
`, guestKeyName, guestKeyName, guestKeyName, hostSSHTarget, hostUser.Username, guestKeyName)

	cmd := exec.CommandContext(ctx, limactlPath, "shell", name, "--", "sh", "-c", script)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	return cmd.Run()
}

// ensureHostSSH makes sure the host's sshd is running, since the agent
// inside the agent VM reaches the host over SSH.
func ensureHostSSH(ctx context.Context) error {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return nil
	}

	if runtime.GOOS == "darwin" {
		if hostSSHReachable(ctx) {
			return nil
		}

		log.Printf("enabling remote login (the agent reaches the host over SSH)")

		return runSudo(ctx, "systemsetup", "-setremotelogin", "on")
	}

	for _, svc := range []string{"ssh", "sshd"} {
		if err := exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", svc).Run(); err == nil {
			return nil
		}
	}

	log.Printf("enabling the host SSH service (the agent reaches the host over SSH)")

	if err := runSudo(ctx, "systemctl", "enable", "--now", "ssh"); err != nil {
		return runSudo(ctx, "systemctl", "enable", "--now", "sshd")
	}

	return nil
}

// hostSSHReachable reports whether the host's sshd accepts connections on
// the default port.
func hostSSHReachable(ctx context.Context) bool {
	dialer := &net.Dialer{Timeout: 3 * time.Second}

	conn, err := dialer.DialContext(ctx, "tcp", "127.0.0.1:22")
	if err != nil {
		return false
	}

	_ = conn.Close()

	return true
}

// ensureHostKey generates the SSH key pair the agent uses to reach the
// host, and authorizes its public key. It returns the private key path.
func ensureHostKey(ctx context.Context) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}

	sshDir := filepath.Join(home, ".ssh")
	keyPath := filepath.Join(sshDir, hostKeyName)

	if _, err := os.Stat(keyPath); errors.Is(err, os.ErrNotExist) {
		gen := exec.CommandContext(ctx, "ssh-keygen", "-t", "ed25519", "-N", "", "-f", keyPath, "-C", "lima-agent")
		gen.Stdout = os.Stdout
		gen.Stderr = os.Stderr

		if err := gen.Run(); err != nil {
			return "", fmt.Errorf("failed to generate the host SSH key: %w", err)
		}
	}

	pub, err := os.ReadFile(keyPath + ".pub")
	if err != nil {
		return "", err
	}

	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		return "", err
	}

	authorized := filepath.Join(sshDir, "authorized_keys")

	existing, err := os.ReadFile(authorized)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	if !strings.Contains(string(existing), string(pub)) {
		f, err := os.OpenFile(authorized, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return "", err
		}

		if _, err := f.Write(pub); err != nil {
			_ = f.Close()

			return "", err
		}

		if err := f.Close(); err != nil {
			return "", err
		}

		log.Printf("authorized the agent's host SSH key in %s", authorized)
	}

	return keyPath, nil
}

// ensureSharedNetwork checks that the Lima network the agent VM attaches
// to is configured on the host.
func ensureSharedNetwork() error {
	cfg, err := networks.LoadConfig()
	if err != nil {
		return err
	}

	if _, err := cfg.Usernet(limactl.SharedNetworkName); err != nil {
		return fmt.Errorf("the %q Lima network is not configured: define it in $LIMA_HOME/_config/networks.yaml and run `limactl sudoers` (the agent VM attaches to it)", limactl.SharedNetworkName)
	}

	return nil
}

// ensureHostsEntry installs the sudoers-granted hosts helper if needed and
// writes the single /etc/hosts entry.
func ensureHostsEntry(ctx context.Context) error {
	if _, err := os.Stat(limactl.AgentHostsHelper); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}

		if err := installHostsHelper(ctx); err != nil {
			return err
		}
	}

	return runSudo(ctx, limactl.AgentHostsHelper, "set", limactl.AgentStaticIP, limactl.AgentHostname)
}

// installHostsHelper writes the hosts helper and its sudoers rule; this is
// the one-time step that may prompt for sudo.
func installHostsHelper(ctx context.Context) error {
	script, err := os.CreateTemp("", "lima-agent-hosts-*")
	if err != nil {
		return err
	}

	defer func() { _ = os.Remove(script.Name()) }()

	if _, err := script.Write([]byte(hostsEntryScript)); err != nil {
		_ = script.Close()

		return err
	}

	if err := script.Close(); err != nil {
		return err
	}

	sudoers, err := os.CreateTemp("", "lima-agent-sudoers-*")
	if err != nil {
		return err
	}

	defer func() { _ = os.Remove(sudoers.Name()) }()

	if _, err := sudoers.Write([]byte(hostsSudoers)); err != nil {
		_ = sudoers.Close()

		return err
	}

	if err := sudoers.Close(); err != nil {
		return err
	}

	if err := runSudo(ctx, "mkdir", "-p", limactl.AgentHostsDir); err != nil {
		return err
	}

	if err := runSudo(ctx, "install", "-m", "0755", script.Name(), limactl.AgentHostsHelper); err != nil {
		return err
	}

	if err := runSudo(ctx, "install", "-m", "0440", sudoers.Name(), limactl.AgentHostsSudoers); err != nil {
		return err
	}

	log.Printf("installed the hosts helper %s and the sudoers rule %s", limactl.AgentHostsHelper, limactl.AgentHostsSudoers)

	return nil
}

// waitForAgent polls the agent's health endpoint until it answers.
func waitForAgent(ctx context.Context) error {
	url := fmt.Sprintf("http://%s:%d/healthz", limactl.AgentStaticIP, limactl.AgentPort)

	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
		if err != nil {
			return err
		}

		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()

			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}

	return fmt.Errorf("the agent did not become healthy at %s; check `limactl shell %s -- systemctl status lima-agent`", url, limactl.AgentVMName)
}

// resolveAgentBinary locates the lima-agent binary to deliver.
func resolveAgentBinary(flagged string) (string, error) {
	if flagged != "" {
		return exec.LookPath(flagged)
	}

	if self, err := os.Executable(); err == nil {
		adjacent := filepath.Join(filepath.Dir(self), "lima-agent")

		if _, err := os.Stat(adjacent); err == nil {
			return adjacent, nil
		}
	}

	return exec.LookPath("lima-agent")
}

func runLimactl(ctx context.Context, limactlPath string, args ...string) error {
	cmd := exec.CommandContext(ctx, limactlPath, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	log.Printf("running: %v", cmd.Args)

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("limactl %s: %w", strings.Join(args, " "), err)
	}

	return nil
}

func runSudo(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "sudo", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("sudo %s: %w", strings.Join(args, " "), err)
	}

	return nil
}

// signalContext returns a context cancelled on SIGINT or SIGTERM.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}
