// lima-agent is a host-side HTTP API that manages Lima instances on
// behalf of an in-cluster controller, using Lima's Go packages.
//
// API:
//
//	GET    /healthz                          -> liveness probe
//	GET    /v1/instances/{name}               -> instance status, plus any operation in progress
//	POST   /v1/instances/{name}/start         -> create+start (body limactl.StartRequest)
//	POST   /v1/instances/{name}/prepare       -> create+download cache+delete, no boot (body limactl.StartRequest)
//	POST   /v1/instances/{name}/restart       -> restart
//	PUT    /v1/instances/{name}               -> edit the instance config (body limactl.StartRequest)
//	DELETE /v1/instances/{name}                -> delete
//	GET    /v1/host                            -> Lima built-in defaults derived from the host
//
// The listener doubles as an HTTP CONNECT proxy: CONNECT requests are
// tunneled to the network addresses of known Lima instances, so clients
// without a route to them can reach the instances over the host.
// Start, prepare and delete are asynchronous: they return 202 and run in
// the background, one operation per instance at a time.
package main

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	gproxy "github.com/elazarl/goproxy"
	"github.com/lima-vm/lima/v2/pkg/instance"
	"github.com/lima-vm/lima/v2/pkg/limatmpl"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/networks"
	"github.com/lima-vm/lima/v2/pkg/networks/usernet"
	"github.com/lima-vm/lima/v2/pkg/store"
	"github.com/lima-vm/lima/v2/pkg/usrlocal"
	"github.com/lima-vm/lima/v2/pkg/yqutil"
	"github.com/pbnjay/memory"

	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

// lbProvisionScript installs HAProxy into the guest.
//
//go:embed scripts/lb-provision.sh
var lbProvisionScript string

// operation identifies a background operation of an instance.
type operation string

const (
	opStart   operation = "start"
	opPrepare operation = "prepare"
	opDelete  operation = "delete"
)

// preempt reports whether the operation cancels an in-flight one.
func (o operation) preempt() bool { return o == opDelete }

// trackedOp is an in-flight operation with the handles needed to preempt it.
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

// newTunnelProxy returns a proxy that tunnels CONNECT requests only to
// network addresses of known Lima instances.
func (a *agent) newTunnelProxy() *gproxy.ProxyHttpServer {
	p := gproxy.NewProxyHttpServer()
	p.Logger = log.New(os.Stderr, "", log.LstdFlags)
	p.OnRequest().HandleConnectFunc(func(target string, ctx *gproxy.ProxyCtx) (*gproxy.ConnectAction, string) {
		host, err := resolveConnectTarget(ctx.Req.Context(), target)
		if err != nil {
			return gproxy.RejectConnect, target
		}

		return gproxy.OkConnect, host
	})

	return p
}

// resolveConnectTarget maps a CONNECT target to a tunneled address.
func resolveConnectTarget(ctx context.Context, target string) (string, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return "", err
	}

	if net.ParseIP(host) != nil {
		return target, nil
	}

	inst, err := findInstance(ctx, strings.TrimSuffix(host, ".internal"))
	if err != nil {
		return "", err
	}

	ips, err := resolveNetworkIPs(ctx, inst)
	if err != nil {
		return "", err
	}

	ip, ok := pickNetworkIP(ips)
	if !ok {
		return "", fmt.Errorf("instance %q has no resolved network address", inst.Name)
	}

	return net.JoinHostPort(ip, port), nil
}

// findInstance looks up an instance by name or by its Lima hostname,
// skipping instances that fail to inspect.
func findInstance(ctx context.Context, name string) (*limatype.Instance, error) {
	names, err := store.Instances()
	if err != nil {
		return nil, err
	}

	for _, n := range names {
		inst, err := store.Inspect(ctx, n)
		if err != nil {
			continue
		}

		if inst.Name == name || inst.Hostname == name {
			return inst, nil
		}
	}

	return nil, fmt.Errorf("no instance named %q", name)
}

// pickNetworkIP chooses a host-routable address for the instance,
// preferring the shared managed network, then the vzNAT address.
func pickNetworkIP(ips map[string]string) (string, bool) {
	if ip, ok := ips[limactl.SharedNetworkName]; ok {
		return ip, true
	}
	if ip, ok := ips[limactl.VZNATNetworkName]; ok {
		return ip, true
	}

	for _, name := range slices.Sorted(maps.Keys(ips)) {
		return ips[name], true
	}

	return "", false
}

func main() {
	listen := flag.String("listen", "127.0.0.1:9785", "TCP address to listen on")
	limactlPath := flag.String("limactl", "limactl", "path to limactl")
	opTimeout := flag.Duration("op-timeout", 15*time.Minute, "timeout for a single limactl operation")

	flag.Parse()

	if os.Geteuid() == 0 {
		log.Fatal("run as your normal user: Lima refuses to run as root")
	}

	path, err := exec.LookPath(*limactlPath)
	if err != nil {
		log.Fatalf("limactl not found: %v", err)
	}

	// Lima resolves templates and the guest agent relative to the running
	// executable; point its resolution at limactl's installation.
	usrlocal.ExecutableViaArgs0 = func() (string, error) { return path, nil }

	a := &agent{binary: path, opTimeout: *opTimeout, ops: map[string]*trackedOp{}}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("GET /v1/instances/{name}", a.get)
	mux.HandleFunc("POST /v1/instances/{name}/start", a.start)
	mux.HandleFunc("POST /v1/instances/{name}/prepare", a.prepare)
	mux.HandleFunc("POST /v1/instances/{name}/restart", a.restart)
	mux.HandleFunc("PUT /v1/instances/{name}", a.update)
	mux.HandleFunc("DELETE /v1/instances/{name}", a.del)
	mux.HandleFunc("PUT /v1/instances/{name}/lb-config", a.lbConfig)
	mux.HandleFunc("GET /v1/host", a.host)

	// CONNECT proxies API server requests via ha-proxy endpoint of the LB VM
	tunnel := a.newTunnelProxy()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			tunnel.ServeHTTP(w, r)
			return
		}

		mux.ServeHTTP(w, r)
	})

	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}

	go func() {
		<-ctx.Done()

		shutdown, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		//nolint:contextcheck // the shutdown deadline must outlive the cancelled parent context
		_ = srv.Shutdown(shutdown)
	}()

	log.Printf("lima-agent listening on %s (limactl: %s)", ln.Addr(), path)

	err = srv.Serve(ln)

	cancel()

	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// host returns the Lima built-in defaults derived from this host.
func (a *agent) host(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, hostDefaults())
}

// hostDefaults mirrors Lima's built-in defaults (pkg/limayaml): CPU count
// capped at 4, memory capped at half the host memory and 4GiB.
func hostDefaults() limactl.HostDefaults {
	return limactl.HostDefaults{
		CPUs:        min(int64(runtime.NumCPU()), 4),
		MemoryBytes: min(int64(memory.TotalMemory())/2, 4*1024*1024*1024),
		Arch:        runtime.GOARCH,
		OS:          runtime.GOOS,
	}
}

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
	// Encode under the lock: the background goroutine mutates the operation.
	writeJSON(w, http.StatusOK, resp)
}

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

// prepare creates the instance, downloads its base images into the
// global Lima cache, and deletes the instance again without booting it.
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

// restart restarts the instance.
func (a *agent) restart(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	//nolint:contextcheck // the operation is deliberately detached from the HTTP request context
	a.launch(w, name, "restart", func(ctx context.Context) error {
		return a.limactlRestart(ctx, name)
	})
}

// update edits the instance's config on disk from the request's template and overrides.
func (a *agent) update(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var req limactl.StartRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	//nolint:contextcheck // the operation is deliberately detached from the HTTP request context
	a.launch(w, name, "update", func(ctx context.Context) error {
		inst, err := store.Inspect(ctx, name)
		if err != nil {
			return err
		}
		return a.updateInstance(ctx, inst, req)
	})
}

// updateInstance writes the resolved config into the instance's lima.yaml on disk.
func (a *agent) updateInstance(ctx context.Context, inst *limatype.Instance, req limactl.StartRequest) error {
	config, err := instanceConfig(ctx, inst.Name, inst, req)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(inst.Dir, filenames.LimaYAML), config, 0o644)
}

// instanceConfig resolves the request's template and overrides into the
// instance's config, falling back to the config currently on disk.
func instanceConfig(ctx context.Context, name string, inst *limatype.Instance, req limactl.StartRequest) ([]byte, error) {
	var config []byte
	switch {
	case req.TemplateYAML != "":
		tmpl := &limatmpl.Template{Name: name, Locator: "-", Bytes: []byte(req.TemplateYAML)}
		if err := tmpl.Embed(ctx, true, true); err != nil {
			return nil, err
		}
		config = tmpl.Bytes
	case req.Template != "" || inst == nil:
		tmpl, err := limatmpl.Read(ctx, name, "template:"+cmp.Or(req.Template, "default"))
		if err != nil {
			return nil, err
		}
		if err := tmpl.Embed(ctx, true, true); err != nil {
			return nil, err
		}
		config = tmpl.Bytes
	default:
		var err error
		config, err = os.ReadFile(filepath.Join(inst.Dir, filenames.LimaYAML))
		if err != nil {
			return nil, err
		}
	}
	exprs, err := configOverrides(req)
	if err != nil {
		return nil, err
	}
	if len(exprs) == 0 {
		return config, nil
	}
	out, err := yqutil.EvaluateExpression(ctx, strings.Join(exprs, " | "), config)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// configOverrides builds the yq expressions applying the request's resource,
// provision and network overrides to a Lima config.
func configOverrides(req limactl.StartRequest) ([]string, error) {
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
	provision := req.Provision
	if req.Flavor == limactl.FlavorLB {
		provision = append(provision, limactl.Provision{Mode: "system", Script: lbProvisionScript})
	}
	if len(provision) > 0 {
		entries, err := json.Marshal(provision)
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
	return exprs, nil
}

// limactlRestart restarts the instance via the limactl binary; the
// in-process instance.Restart would launch lima-agent itself as hostagent.
func (a *agent) limactlRestart(ctx context.Context, name string) error {
	cmd := exec.CommandContext(ctx, a.binary, "restart", name)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	log.Printf("running: %v", cmd.Args)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("limactl restart %s: %w (details in the lima-agent log)", name, err)
	}
	return nil
}

// lbConfig writes the load balancer config into the host-side mount
// directory of the instance.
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

// createInstance materializes a new instance from a template, applying the CPUs/memory/disk overrides as yq expressions.
func (a *agent) createInstance(ctx context.Context, name string, req limactl.StartRequest) (*limatype.Instance, error) {
	config, err := instanceConfig(ctx, name, nil, req)
	if err != nil {
		return nil, err
	}
	return instance.Create(ctx, name, config, false)
}

// resolveNetworkIPs maps each Lima network the instance is attached to
// (named networks and vzNAT) the IP leased to it on that network.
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

// networkAddress resolves the name and the leased address of one Lima
// network entry of the instance.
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
		if leaseAddr == instMAC {
			return ipAddr, true
		}
	}

	return "", false
}

// managedNetworkIP reads the dnsmasq lease file that the managed network's
// privileged helper keeps under its varRun directory. Each lease line reads
// "<end-timestamp> <mac> <ip> <hostname> <*|client-id>".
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
		if len(fields) < 3 || !strings.EqualFold(fields[1], mac) {
			continue
		}

		return fields[2], true
	}

	return "", false
}

// dhcpdLeasesFile is the system DHCP lease file in macOS.
const dhcpdLeasesFile = "/var/db/dhcpd_leases"

// systemDHCPNetworkIP resolves the address leased to the given MAC in the
// macOS system DHCP lease file.
func systemDHCPNetworkIP(mac string) (string, bool) {
	b, err := os.ReadFile(dhcpdLeasesFile)
	if err != nil {
		return "", false
	}

	for _, record := range strings.Split(string(b), "}") {
		rec := parseDHCPRecord(record)
		// Skip leases whose expiry has passed; keep entries without a readable expiry.
		if ts, err := strconv.ParseInt(strings.TrimPrefix(rec.expiry, "0x"), 16, 64); err == nil && ts < time.Now().Unix() {
			continue
		}
		if rec.ip == "" || !strings.EqualFold(rec.mac, mac) {
			continue
		}

		return rec.ip, true
	}

	return "", false
}

// dhcpRecord is one lease entry of the system DHCP lease file.
type dhcpRecord struct {
	ip     string
	mac    string
	expiry string
}

// parseDHCPRecord extracts the lease fields from one brace-delimited record.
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

// limactlStart runs limactl start for the instance and waits until it is
// ready.
func (a *agent) limactlStart(ctx context.Context, name string) error {
	cmd := exec.CommandContext(ctx, a.binary, "start", "--timeout="+a.opTimeout.String(), name)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	log.Printf("running: %v", cmd.Args)

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("limactl start %s: %w (details in the lima-agent log)", name, err)
	}

	return nil
}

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

// launch runs an operation in the background, one per instance at a time.
// Preempting operations cancel and await a running operation first.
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

// awaitPrev waits for the previous operation to finish; a nil or closed channel returns immediately.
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

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.MarshalWrite(w, v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, limactl.ErrorResponse{Error: msg})
}
