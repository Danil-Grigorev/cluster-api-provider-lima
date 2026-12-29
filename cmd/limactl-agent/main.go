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
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lima-vm/lima/v2/pkg/instance"
	"github.com/lima-vm/lima/v2/pkg/instance/hostname"
	"github.com/lima-vm/lima/v2/pkg/limatmpl"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/networks"
	"github.com/lima-vm/lima/v2/pkg/networks/usernet"
	"github.com/lima-vm/lima/v2/pkg/store"
	"github.com/lima-vm/lima/v2/pkg/usrlocal"
	"github.com/lima-vm/lima/v2/pkg/yqutil"
	"github.com/pbnjay/memory"
	"github.com/spf13/cobra"

	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

//go:embed scripts/lb-provision.sh
var lbProvisionScript string

type operation string

// Operations the agent tracks per instance.
const (
	opStart   operation = "start"
	opPrepare operation = "prepare"
	opDelete  operation = "delete"
)

func (o operation) preempt() bool { return o == opDelete }

type trackedOp struct {
	op     *limactl.Operation
	cancel context.CancelFunc
	done   chan struct{}
}

type agent struct {
	binary    string
	opTimeout time.Duration

	mu  sync.Mutex
	ops map[string]*trackedOp // last operation per instance
}

func main() {
	flags := &daemonFlags{}

	cmd := newRootCommand(flags)
	cmd.RunE = func(*cobra.Command, []string) error { return runDaemon(flags) }

	if err := cmd.Execute(); err != nil {
		os.Exit(1)
	}
}

// removeStaleSocket removes a socket path left by a dead agent, but leaves a live listener untouched.
func removeStaleSocket(path string) {
	conn, err := (&net.Dialer{}).Dial("unix", path)
	if err == nil {
		_ = conn.Close()
		return
	}

	_ = os.Remove(path)
}

// runDaemon runs the agent HTTP server on the Unix socket.
func runDaemon(flags *daemonFlags) error {
	path, err := exec.LookPath(flags.limactlPath)
	if err != nil {
		log.Fatalf("limactl not found: %v", err)
	}

	usrlocal.ExecutableViaArgs0 = func() (string, error) { return path, nil }

	a := &agent{binary: path, opTimeout: flags.opTimeout, ops: map[string]*trackedOp{}}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	if err := os.MkdirAll(filepath.Dir(limactl.DefaultSocketPath), 0o755); err != nil {
		log.Fatal(err)
	}

	removeStaleSocket(limactl.DefaultSocketPath)

	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", limactl.DefaultSocketPath)
	if err != nil {
		log.Fatal(err)
	}

	if err := os.Chmod(limactl.DefaultSocketPath, 0o666); err != nil {
		log.Fatal(err)
	}

	defer removeStaleSocket(limactl.DefaultSocketPath)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("GET /v1/instances/{name}", a.get)
	mux.HandleFunc("POST /v1/instances/{name}/start", a.start)
	mux.HandleFunc("POST /v1/instances/{name}/prepare", a.prepare)
	mux.HandleFunc("DELETE /v1/instances/{name}", a.del)
	mux.HandleFunc("PUT /v1/instances/{name}/lb-config", a.lbConfig)
	mux.HandleFunc("GET /v1/host", a.host)

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	go func() {
		<-ctx.Done()

		shutdown, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		//nolint:contextcheck // the shutdown deadline must outlive the cancelled parent context
		_ = srv.Shutdown(shutdown)
	}()

	log.Printf("limactl-agent listening on %s (limactl: %s)", ln.Addr(), path)

	err = srv.Serve(ln)

	cancel()

	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	return nil
}

// host returns the Lima built-in defaults derived from the host.
func (a *agent) host(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, hostDefaults())
}

// hostDefaults returns the Lima built-in defaults derived from this host.
func hostDefaults() limactl.HostDefaults {
	return limactl.HostDefaults{
		CPUs:        min(int64(runtime.NumCPU()), 4),
		MemoryBytes: min(int64(memory.TotalMemory())/2, 4*1024*1024*1024),
		Arch:        runtime.GOARCH,
		OS:          runtime.GOOS,
	}
}

// get returns the instance status, including any operation in flight.
func (a *agent) get(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	var resp limactl.InstanceStatus

	resp.HostVMType = limatype.DefaultDriver()

	var err error

	resp.Instance, err = store.Inspect(r.Context(), name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if resp.Instance != nil {
		resp.NetworkIPs, err = resolveNetworkIPs(r.Context(), resp.Instance)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if op := a.ops[name]; op != nil {
		resp.Operation = op.op
	}

	writeJSON(w, http.StatusOK, resp)
}

// start issues a start operation for the named instance.
func (a *agent) start(w http.ResponseWriter, r *http.Request) {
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
		inst, err := a.createInstance(ctx, name, req)
		if err != nil {
			return err
		}

		return a.limactlStart(ctx, inst.Name)
	})
}

// prepare creates the instance, downloads its base images, and deletes it without booting.
func (a *agent) prepare(w http.ResponseWriter, r *http.Request) {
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
		inst, err := a.createInstance(ctx, name, req)
		if err != nil {
			return err
		}

		prepErr := func() error {
			_, err := instance.Prepare(ctx, inst, "")
			return err
		}()
		if delErr := instance.Delete(ctx, inst, true); delErr != nil {
			return errors.Join(prepErr, delErr)
		}

		return prepErr
	})
}

// lbConfig writes the load balancer config into the instance's host-side config directory.
func (a *agent) lbConfig(w http.ResponseWriter, r *http.Request) {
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

	dir := filepath.Join(limactl.LBConfigDir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	path := filepath.Join(dir, "haproxy.cfg")
	if err := os.WriteFile(path, []byte(req.Config), 0o644); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// createInstance materializes a new instance from a template.
func (a *agent) createInstance(ctx context.Context, name string, req limactl.StartRequest) (*limatype.Instance, error) {
	var tmpl *limatmpl.Template

	switch {
	case req.TemplateYAML != "":
		tmpl = &limatmpl.Template{Name: name, Locator: "-", Bytes: []byte(req.TemplateYAML)}
	default:
		var err error

		tmpl, err = limatmpl.Read(ctx, name, "template:"+cmp.Or(req.Template, "default"))
		if err != nil {
			return nil, err
		}
	}

	if err := tmpl.Embed(ctx, true, true); err != nil {
		return nil, err
	}

	if req.Flavor == limactl.FlavorLB {
		req.Provision = append(req.Provision, limactl.Provision{
			Mode:   "system",
			Script: lbProvisionScript,
		})
	}

	exprs := []string{}
	if req.CPUs > 0 {
		exprs = append(exprs, fmt.Sprintf(".cpus = %d", req.CPUs))
	}

	if req.Memory > 0 {
		exprs = append(exprs, fmt.Sprintf(".memory = %q", fmt.Sprintf("%gGiB", req.Memory)))
	}

	if req.Disk > 0 {
		exprs = append(exprs, fmt.Sprintf(".disk = %q", fmt.Sprintf("%gGiB", req.Disk)))
	}

	if len(req.Provision) > 0 {
		entries, err := json.Marshal(req.Provision)
		if err != nil {
			return nil, err
		}

		exprs = append(exprs, fmt.Sprintf(".provision = ((.provision // []) + %s)", entries))
	}

	if len(req.Networks) > 0 {
		networks, err := json.Marshal(req.Networks)
		if err != nil {
			return nil, err
		}

		exprs = append(exprs, fmt.Sprintf(".networks = %s", networks))
	}

	instHostname := hostname.FromInstName(name)

	hosts, err := json.Marshal(map[string]string{
		fmt.Sprintf("%s.local", instHostname): fmt.Sprintf("%s.internal", instHostname),
	})
	if err != nil {
		return nil, err
	}

	exprs = append(exprs, fmt.Sprintf(".hostResolver.hosts = ((.hostResolver.hosts // {}) + %s)", hosts))

	config := tmpl.Bytes
	if len(exprs) > 0 {
		out, err := yqutil.EvaluateExpression(ctx, strings.Join(exprs, " | "), config)
		if err != nil {
			return nil, err
		}

		config = out
	}

	return instance.Create(ctx, name, config, false)
}

// resolveNetworkIPs maps each Lima network of the instance to its leased IP.
func resolveNetworkIPs(ctx context.Context, inst *limatype.Instance) (map[string]string, error) {
	cfg, err := networks.LoadConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to load the Lima network config: %w", err)
	}

	mac := limayaml.MACAddress(inst.Dir)
	config := cmp.Or(inst.Config, new(limatype.LimaYAML))

	ips := map[string]string{}

	for _, nw := range config.Networks {
		name, ip, ok := networkAddress(ctx, cfg, nw, mac)
		if !ok {
			continue
		}

		ips[name] = ip
	}

	return ips, nil
}

// networkAddress resolves the name and leased address of one Lima network entry.
func networkAddress(ctx context.Context, cfg networks.Config, nw limatype.Network, instMAC string) (name, ip string, ok bool) {
	switch {
	case nw.Lima != "":
		ip, ok := networkIP(ctx, cfg, nw.Lima, instMAC, nw.MACAddress)
		return nw.Lima, ip, ok
	case nw.VZNAT != nil && *nw.VZNAT:
		ip, ok := systemDHCPNetworkIP(nw.MACAddress)
		return limactl.VZNATNetworkName, ip, ok
	}

	return "", "", false
}

// networkIP resolves the IP leased to one of the instance's MAC addresses.
func networkIP(ctx context.Context, cfg networks.Config, name, instMAC, nwMAC string) (string, bool) {
	if isUsernet, err := cfg.Usernet(name); err == nil && !isUsernet {
		mac := cmp.Or(nwMAC, instMAC)
		if ip, ok := managedNetworkIP(cfg, name, mac); ok {
			return ip, true
		}

		return systemDHCPNetworkIP(mac)
	}

	leases, err := usernet.NewClientByName(name).Leases(ctx)
	if err != nil {
		return "", false
	}

	for ipAddr, leaseAddr := range leases {
		if macEqual(leaseAddr, instMAC) {
			return ipAddr, true
		}
	}

	return "", false
}

// managedNetworkIP reads the dnsmasq lease file of the managed network.
func managedNetworkIP(cfg networks.Config, name, mac string) (string, bool) {
	leaseFile := filepath.Join(cfg.Paths.VarRun, fmt.Sprintf("%s_%s.leases", name, networks.LimaPrivilegedNet))

	b, err := os.ReadFile(leaseFile)
	if err != nil {
		return "", false
	}

	for line := range strings.SplitSeq(string(b), "\n") {
		if line == "" || line[0] == '#' {
			continue
		}

		fields := strings.Fields(line)
		if len(fields) < 3 || !macEqual(fields[1], mac) {
			continue
		}

		return fields[2], true
	}

	return "", false
}

// macEqual compares two MAC addresses.
func macEqual(a, b string) bool {
	ha, err := parseMAC(a)
	if err != nil {
		return false
	}

	hb, err := parseMAC(b)

	return err == nil && bytes.Equal(ha, hb)
}

// parseMAC parses a MAC address, zero-padding single-digit octets.
func parseMAC(mac string) (net.HardwareAddr, error) {
	hw, err := net.ParseMAC(mac)
	if err == nil {
		return hw, nil
	}

	parts := strings.Split(mac, ":")
	if len(parts) != 6 {
		return nil, err
	}

	padded := make([]string, 0, len(parts))
	for _, part := range parts {
		if len(part) == 1 {
			part = "0" + part
		}

		padded = append(padded, part)
	}

	return net.ParseMAC(strings.Join(padded, ":"))
}

// dhcpdLeasesFile is the macOS system dhcpd leases file.
const dhcpdLeasesFile = "/var/db/dhcpd_leases"

// systemDHCPNetworkIP reads the IP leased to a MAC from the system dhcpd leases file.
func systemDHCPNetworkIP(mac string) (string, bool) {
	b, err := os.ReadFile(dhcpdLeasesFile)
	if err != nil {
		return "", false
	}

	for _, record := range strings.Split(string(b), "}") {
		rec := parseDHCPRecord(record)
		if ts, err := strconv.ParseInt(strings.TrimPrefix(rec.expiry, "0x"), 16, 64); err == nil && ts < time.Now().Unix() {
			continue
		}

		if rec.ip == "" || !macEqual(rec.mac, mac) {
			continue
		}

		return rec.ip, true
	}

	return "", false
}

type dhcpRecord struct {
	ip     string
	mac    string
	expiry string
}

// parseDHCPRecord parses one record of the dhcpd leases file.
func parseDHCPRecord(record string) dhcpRecord {
	rec := dhcpRecord{}

	for line := range strings.SplitSeq(record, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}

		switch key {
		case "ip_address":
			rec.ip = value
		case "hw_address":
			rec.mac = value
			if _, m, ok := strings.Cut(rec.mac, ","); ok {
				rec.mac = m
			}
		case "lease":
			rec.expiry = value
		}
	}

	return rec
}

// limactlStart shells out to limactl start for the named instance.
func (a *agent) limactlStart(ctx context.Context, name string) error {
	cmd := exec.CommandContext(ctx, a.binary, "start", "--timeout="+a.opTimeout.String(), name)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	log.Printf("running: %v", cmd.Args)

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("limactl start %s: %w (details in the limactl-agent log)", name, err)
	}

	return nil
}

// del issues a delete operation for the named instance.
func (a *agent) del(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, err := store.Inspect(r.Context(), name); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeErr(w, http.StatusNotFound, fmt.Sprintf("instance %q not found", name))
			return
		}

		writeErr(w, http.StatusInternalServerError, err.Error())

		return
	}
	//nolint:contextcheck // the operation is deliberately detached from the HTTP request context
	a.launch(w, name, opDelete, func(ctx context.Context) error {
		inst, err := store.Inspect(ctx, name)
		if errors.Is(err, os.ErrNotExist) {
			log.Printf("Instance %q is already gone", name)
			return nil
		}

		if err != nil {
			return err
		}

		if err := instance.Delete(ctx, inst, true); err != nil {
			return err
		}

		log.Printf("Deleted %q (%q)", name, inst.Dir)

		return nil
	})
}

// launch runs an operation in the background, preempting an in-flight one when possible.
func (a *agent) launch(w http.ResponseWriter, name string, op operation, run func(context.Context) error) {
	a.mu.Lock()
	prev := a.ops[name]

	running := prev != nil && prev.op.State == limactl.OperationRunning
	if running && !op.preempt() {
		a.mu.Unlock()
		log.Printf("Rejecting %s %s: operation %q is in progress", op, name, prev.op.Action)
		writeErr(w, http.StatusConflict, "operation in progress")

		return
	}

	var prevDone <-chan struct{}

	if running {
		log.Printf("Cancelling the in-flight %q operation of %s to proceed with %q", prev.op.Action, name, op)
		prev.cancel()
		prevDone = prev.done
	}

	opCtx, cancel := context.WithTimeout(context.Background(), a.opTimeout)
	tracked := &trackedOp{
		op:     &limactl.Operation{Action: string(op), State: limactl.OperationRunning, StartedAt: time.Now()},
		cancel: cancel,
		done:   make(chan struct{}),
	}
	a.ops[name] = tracked
	writeJSON(w, http.StatusAccepted, tracked.op)
	a.mu.Unlock()

	go func() {
		defer close(tracked.done)

		if err := awaitPrev(opCtx, prevDone); err != nil {
			a.finish(name, tracked, err)
			return
		}

		log.Printf("%s %s: starting", op, name)

		err := run(opCtx)
		a.finish(name, tracked, err)
	}()
}

// awaitPrev waits for a preempted operation to settle.
func awaitPrev(ctx context.Context, prevDone <-chan struct{}) error {
	if prevDone == nil {
		return nil
	}

	select {
	case <-prevDone:
		return nil
	case <-ctx.Done():
		return errors.New("the in-flight operation did not settle within the operation timeout")
	}
}

// finish records the outcome of an operation.
func (a *agent) finish(name string, tracked *trackedOp, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	tracked.op.EndedAt = new(time.Now())

	tracked.op.State = limactl.OperationSucceeded
	if err != nil {
		tracked.op.State = limactl.OperationFailed
		tracked.op.Error = err.Error()
		log.Printf("%s %s failed: %v", tracked.op.Action, name, err)

		return
	}

	log.Printf("%s %s succeeded", tracked.op.Action, name)
}

// writeJSON writes a JSON response.
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.MarshalWrite(w, v)
}

// writeErr writes a limactl-agent error response.
func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, limactl.ErrorResponse{Error: msg})
}
