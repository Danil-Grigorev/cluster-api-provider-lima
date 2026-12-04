// lima-agent is a tiny host-side HTTP API that runs limactl on behalf of
// an in-cluster controller. Run it on the host as your normal user (Lima
// refuses to run as root).
//
// Linux host  (Unix socket, passed into kind via extraMounts):
//
//	lima-agent --socket /tmp/lima-agent/agent.sock --token-file ~/.lima-agent-token
//
// macOS host with Docker Desktop (sockets don't cross the VM boundary):
//
//	lima-agent --listen 127.0.0.1:7788 --token-file ~/.lima-agent-token
//	(pods reach it at http://host.docker.internal:7788)
//
// The wire protocol is defined by the shared types in
// cloud/limactl (cloud/limactl.StartRequest, .InstanceStatus,
// .Operation, ...), the same package that defines the limactl.Client
// interface the controller uses. Clients of this API live in
// cloud/limactl/adapter.
//
// API (all calls need "Authorization: Bearer <token>" when a token is set):
//
//	GET    /healthz                          -> liveness probe
//	GET    /version                           -> limactl.VersionResponse
//	GET    /v1/instances                      -> list all instances (limactl list --json)
//	GET    /v1/instances/{name}               -> limactl.InstanceStatus: one instance,
//	                                             plus any operation in progress
//	POST   /v1/instances/{name}/start         -> create+start (body limactl.StartRequest)
//	                                             or start existing
//	POST   /v1/instances/{name}/stop           -> stop (body limactl.StopRequest)
//	DELETE /v1/instances/{name}                -> delete (always --force)
//
// Start/stop/delete are asynchronous: they return 202 and run in the
// background, one operation per instance at a time. Poll GET /v1/instances/{name}
// from your reconcile loop to see progress and the result.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

type agent struct {
	binary    string
	token     []byte
	templates map[string]bool
	opTimeout time.Duration

	mu  sync.Mutex
	ops map[string]*limactl.Operation // last operation per instance
}

func main() {
	socket := flag.String("socket", "", "Unix socket path to listen on (Linux hosts)")
	listen := flag.String("listen", "", "TCP address to listen on, e.g. 127.0.0.1:7788 (macOS / Docker Desktop)")
	tokenFile := flag.String("token-file", "", "file with a shared bearer token (strongly recommended)")
	limactlPath := flag.String("limactl", "limactl", "path to limactl")
	tmpl := flag.String("allow-templates", "default", "comma-separated templates allowed for new instances")
	opTimeout := flag.Duration("op-timeout", 15*time.Minute, "timeout for a single limactl operation")
	flag.Parse()

	if (*socket == "") == (*listen == "") {
		log.Fatal("set exactly one of --socket or --listen")
	}
	if os.Geteuid() == 0 {
		log.Fatal("run as your normal user: Lima refuses to run as root")
	}
	path, err := exec.LookPath(*limactlPath)
	if err != nil {
		log.Fatalf("limactl not found: %v", err)
	}

	a := &agent{binary: path, templates: map[string]bool{}, opTimeout: *opTimeout, ops: map[string]*limactl.Operation{}}
	for _, t := range strings.Split(*tmpl, ",") {
		if t = strings.TrimSpace(t); t != "" {
			a.templates[t] = true
		}
	}
	if *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			log.Fatalf("read token: %v", err)
		}
		a.token = bytes.TrimSpace(b)
		if len(a.token) == 0 {
			log.Fatal("token file is empty")
		}
	} else if *listen != "" {
		log.Fatal("--token-file is required with --listen")
	} else {
		log.Print("WARNING: no token set; anything that can reach the socket can manage VMs")
	}

	var ln net.Listener
	if *socket != "" {
		if err := os.MkdirAll(filepath.Dir(*socket), 0o755); err != nil {
			log.Fatal(err)
		}
		_ = os.Remove(*socket)
		if ln, err = net.Listen("unix", *socket); err != nil {
			log.Fatal(err)
		}
		// Pods usually run as a different UID than you; access is limited by
		// what is mounted where, plus the token.
		if err := os.Chmod(*socket, 0o666); err != nil {
			log.Fatal(err)
		}
	} else if ln, err = net.Listen("tcp", *listen); err != nil {
		log.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /version", a.version)
	mux.HandleFunc("GET /v1/instances", a.list)
	mux.HandleFunc("GET /v1/instances/{name}", a.get)
	mux.HandleFunc("POST /v1/instances/{name}/start", a.start)
	mux.HandleFunc("POST /v1/instances/{name}/stop", a.stop)
	mux.HandleFunc("DELETE /v1/instances/{name}", a.del)

	srv := &http.Server{Handler: a.auth(mux), ReadHeaderTimeout: 10 * time.Second}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() {
		<-ctx.Done()
		shutdown, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = srv.Shutdown(shutdown)
	}()
	log.Printf("lima-agent listening on %s (limactl: %s)", ln.Addr(), path)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func (a *agent) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(a.token) > 0 && r.URL.Path != "/healthz" {
			got := []byte(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			if subtle.ConstantTimeCompare(got, a.token) != 1 {
				writeErr(w, http.StatusUnauthorized, "unauthorized")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (a *agent) version(w http.ResponseWriter, r *http.Request) {
	out, err := exec.CommandContext(r.Context(), a.binary, "--version").CombinedOutput()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, strings.TrimSpace(string(out)))
		return
	}
	writeJSON(w, http.StatusOK, limactl.VersionResponse{Version: strings.TrimSpace(string(out))})
}

// listInstances runs `limactl list --json`, which prints one JSON object per line.
func (a *agent) listInstances(ctx context.Context, name string) ([]json.RawMessage, error) {
	args := []string{"list", "--json"}
	if name != "" {
		args = append(args, name)
	}
	out, err := exec.CommandContext(ctx, a.binary, args...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, fmt.Errorf("limactl list: %s", strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, err
	}
	items := []json.RawMessage{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if line := bytes.TrimSpace(sc.Bytes()); len(line) > 0 {
			items = append(items, json.RawMessage(append([]byte(nil), line...)))
		}
	}
	return items, sc.Err()
}

// findInstance returns the raw record of the named instance, if present.
func (a *agent) findInstance(ctx context.Context, name string) (json.RawMessage, bool, error) {
	items, err := a.listInstances(ctx, "")
	if err != nil {
		return nil, false, err
	}
	for _, it := range items {
		var meta struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(it, &meta) == nil && meta.Name == name {
			return it, true, nil
		}
	}
	return nil, false, nil
}

func (a *agent) list(w http.ResponseWriter, r *http.Request) {
	items, err := a.listInstances(r.Context(), "")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (a *agent) get(w http.ResponseWriter, r *http.Request) {
	name, ok := validName(w, r)
	if !ok {
		return
	}
	resp := limactl.InstanceStatus{Name: name}
	raw, exists, err := a.findInstance(r.Context(), name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Exists = exists
	resp.Instance = raw

	a.mu.Lock()
	if op := a.ops[name]; op != nil {
		cp := *op
		resp.Operation = &cp
	}
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, resp)
}

func (a *agent) start(w http.ResponseWriter, r *http.Request) {
	name, ok := validName(w, r)
	if !ok {
		return
	}
	var req limactl.StartRequest
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	if req.CPUs < 0 || req.Memory < 0 || req.Disk < 0 {
		writeErr(w, http.StatusBadRequest, "cpus, memory and disk must not be negative")
		return
	}
	_, exists, err := a.findInstance(r.Context(), name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var args []string
	if exists {
		args = []string{"start", "--tty=false", name}
	} else {
		if req.Template == "" {
			req.Template = "default"
		}
		if !a.templates[req.Template] {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("template %q not allowed", req.Template))
			return
		}
		args = []string{"start", "--tty=false", "--name=" + name, "template:" + req.Template}
		if req.CPUs > 0 {
			args = append(args, "--cpus", fmt.Sprintf("%d", req.CPUs))
		}
		if req.Memory > 0 {
			args = append(args, "--memory", fmt.Sprintf("%g", req.Memory))
		}
		if req.Disk > 0 {
			args = append(args, "--disk", fmt.Sprintf("%g", req.Disk))
		}
	}
	a.launch(w, name, "start", args)
}

func (a *agent) stop(w http.ResponseWriter, r *http.Request) {
	name, ok := validName(w, r)
	if !ok {
		return
	}
	var req limactl.StopRequest
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	args := []string{"stop"}
	if req.Force {
		args = append(args, "--force")
	}
	args = append(args, name)
	a.launch(w, name, "stop", args)
}

func (a *agent) del(w http.ResponseWriter, r *http.Request) {
	if name, ok := validName(w, r); ok {
		a.launch(w, name, "delete", []string{"delete", "--force", name})
	}
}

// launch runs limactl in the background; at most one operation per instance.
func (a *agent) launch(w http.ResponseWriter, name, action string, args []string) {
	a.mu.Lock()
	if op := a.ops[name]; op != nil && op.State == limactl.OperationRunning {
		cp := *op
		a.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"error": "operation in progress", "operation": cp})
		return
	}
	op := &limactl.Operation{Action: action, State: limactl.OperationRunning, StartedAt: time.Now()}
	a.ops[name] = op
	cp := *op
	a.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), a.opTimeout)
		defer cancel()
		log.Printf("%s %s: limactl %s", action, name, strings.Join(args, " "))
		out, err := exec.CommandContext(ctx, a.binary, args...).CombinedOutput()
		a.mu.Lock()
		defer a.mu.Unlock()
		now := time.Now()
		op.EndedAt = &now
		op.Output = tail(string(out), 4000)
		if err != nil {
			op.State, op.Error = limactl.OperationFailed, err.Error()
			log.Printf("%s %s failed: %v", action, name, err)
		} else {
			op.State = limactl.OperationSucceeded
			log.Printf("%s %s succeeded", action, name)
		}
	}()
	writeJSON(w, http.StatusAccepted, cp)
}

func validName(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := r.PathValue("name")
	if !nameRE.MatchString(name) {
		writeErr(w, http.StatusBadRequest, "invalid instance name")
		return "", false
	}
	return name, true
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, limactl.ErrorResponse{Error: msg})
}
