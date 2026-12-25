package main

// The remote backend: lima-agent running inside the agent VM. The guest
// carries no Lima of its own, so every operation shells out to limactl on
// the host over SSH (Lima's guest-to-host path). The controller-facing API
// is unchanged; only the backend differs.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/networks"
	"github.com/lima-vm/lima/v2/pkg/networks/usernet"
	"github.com/lima-vm/lima/v2/pkg/yqutil"

	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

// hostInfoScript reports the host facts the Lima built-in defaults derive
// from: CPU count, memory bytes, OS and machine architecture.
const hostInfoScript = `
if [ "$(uname -s)" = "Darwin" ]; then
	cpus=$(sysctl -n hw.ncpu)
	mem=$(sysctl -n hw.memsize)
	os=darwin
else
	cpus=$(nproc)
	mem=$(( $(awk '/MemTotal/ {print $2}' /proc/meminfo) * 1024 ))
	os=linux
fi
arch=$(uname -m)
echo "$cpus $mem $os $arch"
`

// remoteBackend drives a Lima host over SSH.
type remoteBackend struct {
	// target is the SSH target of the host, e.g. "user@host.lima.internal".
	target string
	// opTimeout bounds a single limactl operation.
	opTimeout time.Duration

	mu        sync.Mutex
	machineID string
	limaHome  string
	hostOS    string
}

// ssh runs a command on the host and returns its standard output.
func (r *remoteBackend) ssh(ctx context.Context, stdin io.Reader, command string) (string, error) {
	args := []string{"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new", r.target, command}

	cmd := exec.CommandContext(ctx, "ssh", args...)

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Stdin = stdin

	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("ssh %s: %w: %s", r.target, err, strings.TrimSpace(stderr.String()))
	}

	return stdout.String(), nil
}

// hostBinPath is the PATH prefix guest-to-host commands carry: the host's
// non-interactive shell does not source the login profile that adds the
// Lima install directory, so the bare name would not resolve.
const hostBinPath = "/opt/homebrew/bin:/usr/local/bin"

// limactl runs limactl on the host.
func (r *remoteBackend) limactl(ctx context.Context, args ...string) (string, error) {
	return r.ssh(ctx, nil, "export PATH="+hostBinPath+":$PATH; "+sshQuoteJoin(append([]string{"limactl"}, args...)...))
}

// putFile writes content to a path on the host.
func (r *remoteBackend) putFile(ctx context.Context, path, content string) error {
	_, err := r.ssh(ctx, strings.NewReader(content), "cat > "+sshQuote(path))

	return err
}

// readFile reads a path on the host.
func (r *remoteBackend) readFile(ctx context.Context, path string) (string, error) {
	return r.ssh(ctx, nil, "cat "+sshQuote(path))
}

// errNotFound reports that the instance does not exist on the host.
var errNotFound = errors.New("instance not found")

// inspect returns the instance record or an error wrapping errNotFound.
func (r *remoteBackend) inspect(ctx context.Context, name string) (*limatype.Instance, error) {
	instances, err := r.list(ctx, name)
	if err != nil {
		return nil, err
	}

	for _, inst := range instances {
		if inst.Name == name || inst.Hostname == name {
			return inst, nil
		}
	}

	return nil, errNotFound
}

// findInstance looks up an instance by name or Lima hostname, skipping
// instances that fail to inspect.
func (r *remoteBackend) findInstance(ctx context.Context, name string) (*limatype.Instance, error) {
	name = strings.TrimSuffix(name, ".local")

	instances, err := r.list(ctx)
	if err != nil {
		return nil, err
	}

	for _, inst := range instances {
		if inst.Name == name || inst.Hostname == name {
			return inst, nil
		}
	}

	return nil, fmt.Errorf("no instance named %q", name)
}

// list returns the host's instances, optionally filtered by name. limactl
// reports an unmatched instance by exiting nonzero with no output, which
// reads as an empty list.
func (r *remoteBackend) list(ctx context.Context, names ...string) ([]*limatype.Instance, error) {
	args := append([]string{"list", "--json"}, names...)

	out, err := r.limactl(ctx, args...)
	if err != nil {
		if strings.TrimSpace(out) == "" {
			return nil, nil
		}

		return nil, err
	}

	if strings.TrimSpace(out) == "" {
		return nil, nil
	}

	var instances []*limatype.Instance

	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		var inst limatype.Instance

		if err := json.Unmarshal([]byte(line), &inst); err != nil {
			return nil, fmt.Errorf("parsing limactl list output: %w", err)
		}

		instances = append(instances, &inst)
	}

	return instances, nil
}

// start creates the instance on the host from the request and boots it.
func (r *remoteBackend) start(ctx context.Context, name string, req limactl.StartRequest) error {
	config, err := r.renderTemplate(ctx, name, req)
	if err != nil {
		return err
	}

	path := fmt.Sprintf("/tmp/lima-agent-%s.yaml", name)

	if err := r.putFile(ctx, path, config); err != nil {
		return err
	}

	defer func() {
		_, _ = r.ssh(context.WithoutCancel(ctx), nil, "rm -f "+sshQuote(path))
	}()

	_, err = r.limactl(ctx, "start", "--name="+name, "--timeout="+r.opTimeout.String(), path)

	return err
}

// prepare creates the instance on the host, fills the host-side download
// cache from its template, and deletes the instance again without booting.
func (r *remoteBackend) prepare(ctx context.Context, name string, req limactl.StartRequest) error {
	config, err := r.renderTemplate(ctx, name, req)
	if err != nil {
		return err
	}

	path := fmt.Sprintf("/tmp/lima-agent-%s.yaml", name)

	if err := r.putFile(ctx, path, config); err != nil {
		return err
	}

	if _, err := r.limactl(ctx, "create", "--name="+name, path); err != nil {
		return err
	}

	_, err = r.limactl(ctx, "delete", name)

	return err
}

// delete stops and removes the instance on the host.
func (r *remoteBackend) delete(ctx context.Context, name string) error {
	_, err := r.limactl(ctx, "delete", "--force", name)

	return err
}

// writeLBConfig writes the load balancer config into the host-side mount
// directory of the instance.
func (r *remoteBackend) writeLBConfig(ctx context.Context, name, config string) error {
	dir := filepath.Join(limactl.LBConfigDir, name)
	path := filepath.Join(dir, limactl.LBConfigFile)

	_, err := r.ssh(ctx, strings.NewReader(config), "mkdir -p "+sshQuote(dir)+" && cat > "+sshQuote(path))

	return err
}

// hostDefaults derives the Lima built-in defaults from the host.
func (r *remoteBackend) hostDefaults(ctx context.Context) (limactl.HostDefaults, error) {
	out, err := r.ssh(ctx, nil, hostInfoScript)
	if err != nil {
		return limactl.HostDefaults{}, err
	}

	facts := strings.Fields(out)
	if len(facts) != 4 {
		return limactl.HostDefaults{}, fmt.Errorf("unexpected host info output: %q", out)
	}

	cpus, err := strconv.ParseInt(facts[0], 10, 64)
	if err != nil {
		return limactl.HostDefaults{}, fmt.Errorf("unexpected host CPU count: %q", facts[0])
	}

	memory, err := strconv.ParseInt(facts[1], 10, 64)
	if err != nil {
		return limactl.HostDefaults{}, fmt.Errorf("unexpected host memory: %q", facts[1])
	}

	return applyHostDefaults(cpus, memory, facts[2], facts[3]), nil
}

// hostVMType reports the VM type Lima picks by default on the host: VZ on
// darwin, qemu elsewhere.
func (r *remoteBackend) hostVMType(ctx context.Context) string {
	os, err := r.hostOSName(ctx)
	if err != nil {
		return ""
	}

	if os == "darwin" {
		return limatype.VZ
	}

	return limatype.QEMU
}

// renderTemplate applies a start request to its inline template, mirroring
// the host-side creation path.
func (r *remoteBackend) renderTemplate(ctx context.Context, name string, req limactl.StartRequest) (string, error) {
	if req.TemplateYAML == "" {
		return "", errors.New("the agent inside the agent VM requires an inline template (templateYaml)")
	}

	exprs, err := buildTemplateExpressions(req, name)
	if err != nil {
		return "", err
	}

	config := req.TemplateYAML

	if len(exprs) > 0 {
		out, err := yqutil.EvaluateExpression(ctx, strings.Join(exprs, " | "), []byte(config))
		if err != nil {
			return "", err
		}

		config = string(out)
	}

	return config, nil
}

// networkIPs maps each Lima network the instance is attached to the IP
// leased to it on that network, read from the host's lease files.
func (r *remoteBackend) networkIPs(ctx context.Context, inst *limatype.Instance) map[string]string {
	config := cmp.Or(inst.Config, new(limatype.LimaYAML))

	ips := map[string]string{}

	for _, nw := range config.Networks {
		name, ip, ok := r.networkAddress(ctx, nw, inst)
		if !ok {
			continue
		}

		ips[name] = ip
	}

	return ips
}

// networkAddress resolves the name and the leased address of one Lima
// network entry of the instance.
func (r *remoteBackend) networkAddress(ctx context.Context, nw limatype.Network, inst *limatype.Instance) (name, ip string, ok bool) {
	switch {
	case nw.Lima != "":
		mac, err := r.networkMAC(ctx, nw, inst)
		if err != nil {
			return "", "", false
		}

		ip, ok := r.managedNetworkIP(ctx, nw.Lima, mac)
		if !ok {
			ip, ok = r.usernetNetworkIP(ctx, nw.Lima, mac)
		}

		return nw.Lima, ip, ok
	case nw.VZNAT != nil && *nw.VZNAT:
		ip, ok := r.systemDHCPNetworkIP(ctx, macFromPinnedConfig(inst))
		return limactl.VZNATNetworkName, ip, ok
	}

	return "", "", false
}

// networkMAC returns the MAC Lima assigns one network entry: the
// instance-derived address for the user-mode network, the config one else.
func (r *remoteBackend) networkMAC(ctx context.Context, nw limatype.Network, inst *limatype.Instance) (string, error) {
	if nw.Lima != limactl.UserV2NetworkName && nw.MACAddress != "" {
		return nw.MACAddress, nil
	}

	machineID, err := r.hostMachineID(ctx)
	if err != nil {
		return "", err
	}

	return macFromMachineID(machineID, inst.Dir), nil
}

// macFromMachineID mirrors limayaml.MACAddress, which derives an instance's
// MAC address from the host's machine ID and the instance directory.
func macFromMachineID(machineID, instanceDir string) string {
	sha := sha256.Sum256([]byte(machineID + instanceDir))
	hw := append(net.HardwareAddr{0x52, 0x55, 0x55}, sha[0:3]...)

	return hw.String()
}

// macFromPinnedConfig returns the instance's pinned MAC address, when the
// config carries one.
func macFromPinnedConfig(inst *limatype.Instance) string {
	config := cmp.Or(inst.Config, new(limatype.LimaYAML))
	for _, nw := range config.Networks {
		if nw.MACAddress != "" {
			return nw.MACAddress
		}
	}

	return ""
}

// managedNetworkIP reads the dnsmasq lease file that the managed network's
// privileged helper keeps on the host.
func (r *remoteBackend) managedNetworkIP(ctx context.Context, name, mac string) (string, bool) {
	varRun := "/run/lima"

	if os, err := r.hostOSName(ctx); err == nil && os == "darwin" {
		varRun = "/private/var/run/lima"
	}

	content, err := r.readFile(ctx, filepath.Join(varRun, fmt.Sprintf("%s_%s.leases", name, networks.LimaPrivilegedNet)))
	if err != nil {
		return "", false
	}

	return managedLeaseIP(content, mac)
}

// usernetNetworkIP queries the user-mode network daemon over its endpoint
// socket; the daemon persists its lease file only when it stops.
func (r *remoteBackend) usernetNetworkIP(ctx context.Context, name, mac string) (string, bool) {
	home, err := r.limaHomeDir(ctx)
	if err != nil {
		return "", false
	}

	sock := filepath.Join(home, "_networks", name, fmt.Sprintf("%s_%s.sock", name, usernet.EndpointSock))

	out, err := r.ssh(ctx, nil, "curl -fsS --unix-socket "+sshQuote(sock)+" http://lima/services/dhcp/leases")
	if err != nil {
		return "", false
	}

	var leases map[string]string
	if err := json.UnmarshalRead(strings.NewReader(out), &leases); err != nil {
		return "", false
	}

	for ip, leaseMAC := range leases {
		if macEqual(leaseMAC, mac) {
			return ip, true
		}
	}

	return "", false
}

// systemDHCPNetworkIP resolves the address leased to the given MAC in the
// host's system DHCP lease file.
func (r *remoteBackend) systemDHCPNetworkIP(ctx context.Context, mac string) (string, bool) {
	content, err := r.readFile(ctx, dhcpdLeasesFile)
	if err != nil {
		return "", false
	}

	return systemDHCPLeaseIP(content, mac)
}

// hostOSName returns the host's GOOS-style OS name, e.g. "darwin".
func (r *remoteBackend) hostOSName(ctx context.Context) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.hostOS != "" {
		return r.hostOS, nil
	}

	out, err := r.ssh(ctx, nil, "uname -s")
	if err != nil {
		return "", err
	}

	switch strings.TrimSpace(out) {
	case "Darwin":
		r.hostOS = "darwin"
	case "Linux":
		r.hostOS = "linux"
	default:
		return "", fmt.Errorf("unsupported host OS: %q", strings.TrimSpace(out))
	}

	return r.hostOS, nil
}

// hostMachineID returns the host's machine ID, the seed of Lima's derived
// MAC addresses.
func (r *remoteBackend) hostMachineID(ctx context.Context) (string, error) {
	os, err := r.hostOSName(ctx)
	if err != nil {
		return "", err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.machineID != "" {
		return r.machineID, nil
	}

	var id string

	if os == "darwin" {
		id, err = darwinMachineID(ctx, r)
	} else {
		id, err = linuxMachineID(ctx, r)
	}

	if err != nil {
		return "", err
	}

	r.machineID = id

	return id, nil
}

var darwinMachineIDPattern = regexp.MustCompile(`<key>IOPlatformUUID</key>\s*<string>([^<]+)</string>`)

func darwinMachineID(ctx context.Context, r *remoteBackend) (string, error) {
	out, err := r.ssh(ctx, nil, "ioreg -a -d2 -c IOPlatformExpertDevice")
	if err != nil {
		return "", err
	}

	m := darwinMachineIDPattern.FindStringSubmatch(out)
	if m == nil {
		return "", errors.New("IOPlatformUUID not found")
	}

	return m[1], nil
}

func linuxMachineID(ctx context.Context, r *remoteBackend) (string, error) {
	for _, path := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		out, err := r.readFile(ctx, path)
		if err == nil && strings.TrimSpace(out) != "" {
			return strings.TrimSpace(out), nil
		}
	}

	return "", errors.New("no machine-id found on the host")
}

// limaHomeDir returns the host's Lima home directory.
func (r *remoteBackend) limaHomeDir(ctx context.Context) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.limaHome != "" {
		return r.limaHome, nil
	}

	out, err := r.ssh(ctx, nil, "echo ${LIMA_HOME:-$HOME/.lima}")
	if err != nil {
		return "", err
	}

	r.limaHome = strings.TrimSpace(out)

	return r.limaHome, nil
}

// applyHostDefaults mirrors Lima's built-in defaults: CPU count capped at 4,
// memory capped at half the host memory and 4GiB.
func applyHostDefaults(cpus, memoryBytes int64, goos, unameMachine string) limactl.HostDefaults {
	arch := unameMachine
	switch unameMachine {
	case "x86_64":
		arch = "amd64"
	case "aarch64", "arm64":
		arch = "arm64"
	}

	return limactl.HostDefaults{
		CPUs:        min(cpus, 4),
		MemoryBytes: min(memoryBytes/2, 4*1024*1024*1024),
		Arch:        arch,
		OS:          goos,
	}
}

// sshQuote quotes one argument for the host's shell.
func sshQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// sshQuoteJoin quotes and joins arguments for the host's shell.
func sshQuoteJoin(args ...string) string {
	quoted := make([]string, 0, len(args))
	for _, arg := range args {
		quoted = append(quoted, sshQuote(arg))
	}

	return strings.Join(quoted, " ")
}

// remoteGet serves GET /v1/instances/{name} from the host over SSH.
func (a *agent) remoteGet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	var resp limactl.InstanceStatus

	resp.HostVMType = a.remote.hostVMType(r.Context())

	inst, err := a.remote.inspect(r.Context(), name)
	if err != nil && !errors.Is(err, errNotFound) {
		writeErr(w, http.StatusInternalServerError, err.Error())

		return
	}

	resp.Instance = inst

	if inst != nil {
		resp.NetworkIPs = a.remote.networkIPs(r.Context(), inst)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if op := a.ops[name]; op != nil {
		resp.Operation = op.op
	}

	writeJSON(w, http.StatusOK, resp)
}

// remoteStart serves POST /v1/instances/{name}/start against the host.
func (a *agent) remoteStart(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	var req limactl.StartRequest

	if r.ContentLength != 0 {
		if err := json.UnmarshalRead(r.Body, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")

			return
		}
	}

	//nolint:contextcheck // the operation is deliberately detached from the HTTP request context
	a.launch(w, name, opStart, func(ctx context.Context) error {
		return a.remote.start(ctx, name, req)
	})
}

// remotePrepare serves POST /v1/instances/{name}/prepare against the host.
func (a *agent) remotePrepare(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	var req limactl.StartRequest

	if r.ContentLength != 0 {
		if err := json.UnmarshalRead(r.Body, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")

			return
		}
	}

	//nolint:contextcheck // the operation is deliberately detached from the HTTP request context
	a.launch(w, name, opPrepare, func(ctx context.Context) error {
		return a.remote.prepare(ctx, name, req)
	})
}

// remoteDel serves DELETE /v1/instances/{name} against the host.
func (a *agent) remoteDel(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	if _, err := a.remote.inspect(r.Context(), name); err != nil {
		if errors.Is(err, errNotFound) {
			writeErr(w, http.StatusNotFound, fmt.Sprintf("instance %q not found", name))
		} else {
			writeErr(w, http.StatusInternalServerError, err.Error())
		}

		return
	}

	//nolint:contextcheck // the operation is deliberately detached from the HTTP request context
	a.launch(w, name, opDelete, func(ctx context.Context) error {
		return a.remote.delete(ctx, name)
	})
}

// remoteLBConfig serves PUT /v1/instances/{name}/lb-config against the host.
func (a *agent) remoteLBConfig(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" || filepath.Base(name) != name {
		writeErr(w, http.StatusBadRequest, "invalid instance name")

		return
	}

	var req limactl.LBConfigRequest

	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")

		return
	}

	if err := a.remote.writeLBConfig(r.Context(), name, req.Config); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// remoteHost serves GET /v1/host from the host over SSH.
func (a *agent) remoteHost(w http.ResponseWriter, r *http.Request) {
	defaults, err := a.remote.hostDefaults(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())

		return
	}

	writeJSON(w, http.StatusOK, defaults)
}

// resolveConnectTarget maps a CONNECT target to a tunneled address, on the
// host when the agent runs remotely.
func (a *agent) resolveConnectTarget(ctx context.Context, target string) (string, error) {
	if a.remote != nil {
		return a.remoteResolveConnectTarget(ctx, target)
	}

	return resolveConnectTarget(ctx, target)
}

// remoteResolveConnectTarget maps a CONNECT target to the host-side address
// of a known Lima instance.
func (a *agent) remoteResolveConnectTarget(ctx context.Context, target string) (string, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return "", err
	}

	if net.ParseIP(host) != nil {
		return target, nil
	}

	inst, err := a.remote.findInstance(ctx, host)
	if err != nil {
		return "", err
	}

	ips := a.remote.networkIPs(ctx, inst)

	ip, ok := pickNetworkIP(ips)
	if !ok {
		return "", fmt.Errorf("instance %q has no resolved network address", inst.Name)
	}

	return net.JoinHostPort(ip, port), nil
}
