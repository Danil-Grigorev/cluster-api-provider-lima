// lima-agent is a tiny host-side HTTP API that manages Lima instances on
// behalf of an in-cluster controller, using Lima's Go packages directly.
//
// Linux host with a kind cluster: kind pods can't reach the host's
// loopback, so the agent listens on an address reachable from the kind
// network, and the controller uses the network's gateway IP:
//
//	lima-agent --listen 0.0.0.0:7788 --token-file ~/.lima-agent-token
//	(controller endpoint: http://172.18.0.1:7788 — verify with
//	`docker network inspect kind`; listening on 172.18.0.1:7788 instead
//	keeps the agent off the LAN, but the cluster must exist first)
//
// macOS host with Docker Desktop:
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
//	GET    /v1/instances/{name}               -> limactl.InstanceStatus: one instance,
//	                                             plus any operation in progress
//	POST   /v1/instances/{name}/start         -> create+start (body limactl.StartRequest)
//	DELETE /v1/instances/{name}                -> delete (always --force)
//
// Start/delete are asynchronous: they return 202 and run in the
// background, one operation per instance at a time. Poll GET /v1/instances/{name}
// from your reconcile loop to see progress and the result.
package main

import (
	"bytes"
	"cmp"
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
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lima-vm/lima/v2/pkg/autostart"
	"github.com/lima-vm/lima/v2/pkg/instance"
	"github.com/lima-vm/lima/v2/pkg/limatmpl"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/store"
	"github.com/lima-vm/lima/v2/pkg/yqutil"

	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
)

type agent struct {
	binary    string
	token     []byte
	opTimeout time.Duration

	mu  sync.Mutex
	ops map[string]*limactl.Operation // last operation per instance
}

func main() {
	socket := flag.String("socket", "", "Unix socket path to listen on (Linux hosts)")
	listen := flag.String("listen", "", "TCP address to listen on, e.g. 127.0.0.1:7788 (macOS / Docker Desktop)")
	tokenFile := flag.String("token-file", "", "file with a shared bearer token (strongly recommended)")
	limactlPath := flag.String("limactl", "limactl", "path to limactl")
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

	a := &agent{binary: path, opTimeout: *opTimeout, ops: map[string]*limactl.Operation{}}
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
	mux.HandleFunc("GET /v1/instances/{name}", a.get)
	mux.HandleFunc("POST /v1/instances/{name}/start", a.start)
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

func (a *agent) get(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	resp := limactl.InstanceStatus{Name: name}
	inst, err := store.Inspect(r.Context(), name)
	switch {
	case err == nil:
		resp.Instance, resp.Exists = inst, true
	case errors.Is(err, os.ErrNotExist):
		resp.Exists = false
	default:
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	a.mu.Lock()
	if op := a.ops[name]; op != nil {
		resp.Operation = op
	}
	// Encode under the lock so the background goroutine cannot race
	// with the JSON encoder; no snapshot copy needed.
	writeJSON(w, http.StatusOK, resp)
	a.mu.Unlock()
}

func (a *agent) start(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var req limactl.StartRequest
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	a.launch(w, name, "start", func(ctx context.Context) error {
		inst, err := a.createInstance(ctx, name, req)
		if err != nil {
			return err
		}
		// StartWithPaths checks autostart registration itself and delegates
		// to the autostart manager when the instance is registered; Lima
		// starts the VM by launching "limactl hostagent" in the background,
		// so the limactl binary is still needed on the host.
		return instance.StartWithPaths(ctx, inst, false, false, a.binary, "")
	})
}

// createInstance materializes a new instance from a template, applying
// the CPUs/memory/disk overrides the same way "limactl start --cpus ..."
// does (yq expressions evaluated against the template YAML).
func (a *agent) createInstance(ctx context.Context, name string, req limactl.StartRequest) (*limatype.Instance, error) {
	req.Template = cmp.Or(req.Template, "default")
	tmpl, err := limatmpl.Read(ctx, name, "template:"+req.Template)
	if err != nil {
		return nil, err
	}
	if err := tmpl.Embed(ctx, true, true); err != nil {
		return nil, err
	}
	var exprs []string
	if req.CPUs > 0 {
		exprs = append(exprs, fmt.Sprintf(".cpus = %d", req.CPUs))
	}
	if req.Memory > 0 {
		exprs = append(exprs, fmt.Sprintf(".memory = %q", fmt.Sprintf("%gGiB", req.Memory)))
	}
	if req.Disk > 0 {
		exprs = append(exprs, fmt.Sprintf(".disk = %q", fmt.Sprintf("%gGiB", req.Disk)))
	}
	config := tmpl.Bytes
	if len(exprs) > 0 {
		if config, err = yqutil.EvaluateExpression(ctx, strings.Join(exprs, " | "), config); err != nil {
			return nil, err
		}
	}
	return instance.Create(ctx, name, config, false)
}

func (a *agent) del(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	a.launch(w, name, "delete", func(ctx context.Context) error {
		inst, err := store.Inspect(ctx, name)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// Mirrors "limactl delete": nothing to delete.
				return nil
			}
			return err
		}
		if err := instance.Delete(ctx, inst, true); err != nil {
			return err
		}
		if registered, err := autostart.IsRegistered(ctx, inst); err != nil && !errors.Is(err, autostart.ErrNotSupported) {
			log.Printf("Failed to check if the autostart entry for instance %q is registered: %v", name, err)
		} else if registered {
			if err := autostart.UnregisterFromStartAtLogin(ctx, inst); err != nil {
				log.Printf("Failed to unregister the autostart entry for instance %q: %v", name, err)
			} else {
				log.Printf("The autostart entry for instance %q has been unregistered", name)
			}
		}
		log.Printf("Deleted %q (%q)", name, inst.Dir)
		return nil
	})
}

// launch runs an operation in the background; at most one operation per
// instance at a time.
func (a *agent) launch(w http.ResponseWriter, name, action string, run func(context.Context) error) {
	a.mu.Lock()
	if op := a.ops[name]; op != nil && op.State == limactl.OperationRunning {
		a.mu.Unlock()
		writeErr(w, http.StatusConflict, "operation in progress")
		return
	}
	op := &limactl.Operation{Action: action, State: limactl.OperationRunning, StartedAt: time.Now()}
	a.ops[name] = op
	// Encode the response while still holding the lock, so the
	// background goroutine cannot race with the JSON encoder.
	writeJSON(w, http.StatusAccepted, op)
	a.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), a.opTimeout)
		defer cancel()
		log.Printf("%s %s: starting", action, name)
		err := run(ctx)
		a.mu.Lock()
		defer a.mu.Unlock()
		now := time.Now()
		op.EndedAt = &now
		if err != nil {
			op.State, op.Error = limactl.OperationFailed, err.Error()
			log.Printf("%s %s failed: %v", action, name, err)
		} else {
			op.State = limactl.OperationSucceeded
			log.Printf("%s %s succeeded", action, name)
		}
	}()
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, limactl.ErrorResponse{Error: msg})
}
