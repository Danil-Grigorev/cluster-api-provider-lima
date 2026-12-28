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
	stdlog "log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	gproxy "github.com/elazarl/goproxy"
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

// DefaultCacheTTL is how long a resolved instance address stays cached.
const DefaultCacheTTL = 30 * time.Second

// ConnectProxy is a CONNECT-only HTTP proxy that tunnels to Lima
// instances by the addresses recorded in LimaCluster and LimaMachine
// status, so clients that cannot route to the VM networks can reach
// the workload API server through the controller pod.
type ConnectProxy struct {
	Client client.Client
	Addr   string

	cacheTTL time.Duration
	cacheMu  sync.Mutex
	cache    map[string]resolvedEntry
}

// resolvedEntry is a cached resolution of an instance name to an address.
type resolvedEntry struct {
	addr      string
	expiresAt time.Time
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

	//nolint:contextcheck // the goproxy callback fixes its signature; the request context is taken from ctx.Req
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
	tunnel := p.newTunnelProxy()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}

		tunnel.ServeHTTP(w, r)
	})
}

// newTunnelProxy returns a proxy that tunnels CONNECT requests only to
// addresses of known Lima instances recorded in the cluster status.
func (p *ConnectProxy) newTunnelProxy() *gproxy.ProxyHttpServer {
	proxy := gproxy.NewProxyHttpServer()
	proxy.Logger = stdlog.New(os.Stderr, "", stdlog.LstdFlags)
	proxy.OnRequest().HandleConnectFunc(func(target string, ctx *gproxy.ProxyCtx) (*gproxy.ConnectAction, string) {
		addr, err := p.resolve(ctx.Req.Context(), target)
		if err != nil {
			return gproxy.RejectConnect, target
		}

		return gproxy.OkConnect, addr
	})

	return proxy
}

// resolve maps a CONNECT target to a tunneled address, caching resolved
// addresses per instance name for cacheTTL.
func (p *ConnectProxy) resolve(ctx context.Context, target string) (string, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return "", err
	}

	if net.ParseIP(host) != nil {
		return target, nil
	}

	name := strings.TrimSuffix(host, ".local")

	p.cacheMu.Lock()
	entry, cached := p.cache[name]
	p.cacheMu.Unlock()

	if cached && time.Now().Before(entry.expiresAt) {
		return net.JoinHostPort(entry.addr, port), nil
	}

	addr, found, err := lookupAddress(ctx, p.Client, name)
	if err != nil {
		return "", err
	}

	if !found {
		return "", fmt.Errorf("no Lima instance %q in status", host)
	}

	ttl := p.cacheTTL
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}

	p.cacheMu.Lock()
	if p.cache == nil {
		p.cache = map[string]resolvedEntry{}
	}

	p.cache[name] = resolvedEntry{addr: addr, expiresAt: time.Now().Add(ttl)}
	p.cacheMu.Unlock()

	return net.JoinHostPort(addr, port), nil
}

// lookupAddress resolves an instance name to a recorded address, preferring
// the load balancer address of a LimaCluster over LimaMachine addresses.
func lookupAddress(ctx context.Context, k8s client.Client, name string) (addr string, ok bool, err error) {
	if addr, ok, err := lbAddressFromStatus(ctx, k8s, name); err != nil || ok {
		return addr, ok, err
	}

	return machineAddressFromStatus(ctx, k8s, name)
}

// lbAddress returns the load balancer address recorded in the status of
// the LimaCluster whose load balancer hostname is name.
func lbAddressFromStatus(ctx context.Context, k8s client.Client, name string) (addr string, ok bool, err error) {
	clusters := &infrav1alpha1.LimaClusterList{}
	if err := k8s.List(ctx, clusters); err != nil {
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
func machineAddressFromStatus(ctx context.Context, k8s client.Client, name string) (addr string, ok bool, err error) {
	machines := &infrav1alpha1.LimaMachineList{}
	if err := k8s.List(ctx, machines); err != nil {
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
