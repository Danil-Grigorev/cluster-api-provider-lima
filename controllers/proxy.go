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
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/lima-vm/lima/v2/pkg/instance/hostname"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// DefaultProxyAddr is the loopback address the CONNECT proxy listens on.
const DefaultProxyAddr = "127.0.0.1:9785"

// DefaultProxyURL is the proxy URL stamped into workload kubeconfigs.
const DefaultProxyURL = "http://127.0.0.1:9785"

// ConnectProxy is a CONNECT-only HTTP proxy that tunnels to Lima
// instances by the addresses recorded in LimaCluster and LimaMachine
// status, so clients that cannot route to the VM networks can reach
// the workload API server through the controller pod.
type ConnectProxy struct {
	Client client.Client
	Addr   string
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limaclusters,verbs=get;list;watch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=limamachines,verbs=get;list;watch

// Start serves the CONNECT proxy until ctx is done.
func (p *ConnectProxy) Start(ctx context.Context) error {
	addr := p.Addr
	if addr == "" {
		addr = DefaultProxyAddr
	}

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}

	srv := &http.Server{Handler: p.handler(), ReadHeaderTimeout: 10 * time.Second}

	go func() {
		<-ctx.Done()

		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()

		_ = srv.Shutdown(shutdownCtx)
	}()

	log.FromContext(ctx).Info("starting CONNECT proxy", "addr", addr)

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	return nil
}

func (p *ConnectProxy) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}

		p.connect(w, r)
	})
}

func (p *ConnectProxy) connect(w http.ResponseWriter, r *http.Request) {
	target := r.Host
	if target == "" {
		target = r.URL.Host
	}

	host, port, err := net.SplitHostPort(target)
	if err != nil {
		http.Error(w, "invalid CONNECT target", http.StatusBadRequest)
		return
	}

	upstreamAddr, err := p.resolve(r.Context(), host, port)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	upstream, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(r.Context(), "tcp", upstreamAddr)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = upstream.Close() }()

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

	_, _ = io.Copy(conn, upstream)
}

// resolve maps a CONNECT host to a dialable address: IP literals pass
// through, load balancer hostnames use LimaCluster status, and machine
// hostnames use LimaMachine status.
func (p *ConnectProxy) resolve(ctx context.Context, host, port string) (string, error) {
	if net.ParseIP(host) != nil {
		return net.JoinHostPort(host, port), nil
	}

	name := strings.TrimSuffix(host, ".local")

	if addr, ok, err := p.lbAddress(ctx, name); err != nil {
		return "", err
	} else if ok {
		return net.JoinHostPort(addr, port), nil
	}

	if addr, ok, err := p.machineAddress(ctx, name); err != nil {
		return "", err
	} else if ok {
		return net.JoinHostPort(addr, port), nil
	}

	return "", fmt.Errorf("no Lima instance %q in status", host)
}

// lbAddress returns the load balancer address recorded in the status of
// the LimaCluster whose load balancer hostname is name.
func (p *ConnectProxy) lbAddress(ctx context.Context, name string) (addr string, ok bool, err error) {
	clusters := &infrav1alpha1.LimaClusterList{}
	if err := p.Client.List(ctx, clusters); err != nil {
		return "", false, err
	}

	for _, cluster := range clusters.Items {
		if strings.TrimSuffix(lbHostname(LBInstanceName(&cluster)), ".local") == name && cluster.Status.LoadBalancerAddress != "" {
			return cluster.Status.LoadBalancerAddress, true, nil
		}
	}

	return "", false, nil
}

// machineAddress returns the first internal address recorded in the
// status of the LimaMachine whose hostname is name.
func (p *ConnectProxy) machineAddress(ctx context.Context, name string) (addr string, ok bool, err error) {
	machines := &infrav1alpha1.LimaMachineList{}
	if err := p.Client.List(ctx, machines); err != nil {
		return "", false, err
	}

	for _, machine := range machines.Items {
		if hostname.FromInstName(InstanceName(&machine)) != name {
			continue
		}

		for _, addr := range machine.Status.Addresses {
			if addr.Type == clusterv1.MachineInternalIP {
				return addr.Address, true, nil
			}
		}
	}

	return "", false, nil
}
