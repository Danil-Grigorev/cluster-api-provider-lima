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

package controllers

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/log"
)

// DefaultProxyAddr is the address the CONNECT proxy listens on inside
// the manager pod. It is not loopback: other pods reach it through the
// controller-manager Service, so the pod needs no hostNetwork.
const DefaultProxyAddr = ":9785"

// DefaultProxyURL is the proxy URL stamped into workload kubeconfigs,
// reachable from any pod in the management cluster via the Service.
const DefaultProxyURL = "http://controller-manager.cali-system.svc.cluster.local:9785"

// AgentSocketPath is the fixed in-pod path of the agent's Unix socket,
// mounted from the host socket. The agent server owns the proxy logic;
// this process only forwards CONNECT requests to it.
const AgentSocketPath = "/var/run/lima-agent/agent.sock"

// ConnectProxy forwards CONNECT requests from other pods to the agent
// over its Unix socket, where the agent tunnels them to Lima instances.
type ConnectProxy struct {
	Addr       string
	SocketPath string
}

// Start serves the CONNECT proxy until ctx is done.
func (p *ConnectProxy) Start(ctx context.Context) error {
	addr := p.Addr
	if addr == "" {
		addr = DefaultProxyAddr
	}

	socketPath := p.SocketPath
	if socketPath == "" {
		socketPath = AgentSocketPath
	}

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}

	srv := &http.Server{Handler: p.handler(socketPath), ReadHeaderTimeout: 10 * time.Second}

	go func() {
		<-ctx.Done()

		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()

		_ = srv.Shutdown(shutdownCtx)
	}()

	log.FromContext(ctx).Info("starting CONNECT proxy", "addr", addr, "agent-socket", socketPath)

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	return nil
}

func (p *ConnectProxy) handler(socketPath string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)

			return
		}

		p.forward(w, r, socketPath)
	})
}

// forward relays one CONNECT request to the agent over the Unix socket
// and, once the agent accepts the tunnel, copies bytes both ways.
func (p *ConnectProxy) forward(w http.ResponseWriter, r *http.Request, socketPath string) {
	upstream, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(r.Context(), "unix", socketPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)

		return
	}

	defer func() { _ = upstream.Close() }()

	if _, err := fmt.Fprintf(upstream, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", r.Host, r.Host); err != nil {
		return
	}

	reader := bufio.NewReader(upstream)

	status, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(status, " 200 ") {
		http.Error(w, "agent refused the CONNECT request", http.StatusBadGateway)

		return
	}

	for {
		line, err := reader.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
	}

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)

		return
	}

	conn, rw, err := hijacker.Hijack()
	if err != nil {
		return
	}

	defer func() { _ = conn.Close() }()

	if _, err := rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}

	if err := rw.Flush(); err != nil {
		return
	}

	go func() {
		_, _ = io.Copy(upstream, conn)
		_ = upstream.Close()
		_ = conn.Close()
	}()

	_, _ = io.Copy(conn, reader)
}
