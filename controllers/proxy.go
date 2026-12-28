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
	"cmp"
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
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// DefaultProxyAddr is the address the CONNECT proxy listens on.
const DefaultProxyAddr = "0.0.0.0:9785"

// DefaultProxyURL is the proxy URL stamped into workload kubeconfigs.
const DefaultProxyURL = "http://controller-manager.cali-system.svc:9785"

// AddressCache maps Lima instance hostnames to the addresses the CONNECT
// proxy tunnels to. The LimaCluster reconciler populates it.
type AddressCache struct {
	mu    sync.RWMutex
	addrs map[string]string
}

// NewAddressCache returns an empty AddressCache.
func NewAddressCache() *AddressCache {
	return &AddressCache{addrs: map[string]string{}}
}

// Set records the address a Lima instance hostname tunnels to.
func (c *AddressCache) Set(name, addr string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.addrs[name] = addr
}

// Get returns the address recorded for a Lima instance hostname.
func (c *AddressCache) Get(name string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	addr, ok := c.addrs[name]

	return addr, ok
}

// ConnectProxy is a CONNECT-only HTTP proxy that tunnels to Lima
// instances by the addresses recorded in the address cache, so clients
// that cannot route to the VM networks can reach the workload API
// server through the controller pod.
type ConnectProxy struct {
	Addresses *AddressCache
	Addr      string
}

// Start serves the CONNECT proxy until ctx is done.
func (p *ConnectProxy) Start(ctx context.Context) error {
	addr := cmp.Or(p.Addr, DefaultProxyAddr)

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
// addresses recorded in the address cache.
func (p *ConnectProxy) newTunnelProxy() *gproxy.ProxyHttpServer {
	proxy := gproxy.NewProxyHttpServer()
	proxy.Logger = stdlog.New(os.Stderr, "", stdlog.LstdFlags)
	proxy.OnRequest().HandleConnectFunc(func(target string, ctx *gproxy.ProxyCtx) (*gproxy.ConnectAction, string) {
		addr, err := p.resolve(target)
		if err != nil {
			return gproxy.RejectConnect, target
		}

		return gproxy.OkConnect, addr
	})

	return proxy
}

// resolve maps a CONNECT target to an address recorded in the cache.
func (p *ConnectProxy) resolve(target string) (string, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return "", err
	}

	if net.ParseIP(host) != nil {
		return target, nil
	}

	name := strings.TrimSuffix(host, ".local")

	addr, ok := p.Addresses.Get(name)
	if !ok {
		return "", fmt.Errorf("no Lima instance %q in the proxy address cache", host)
	}

	return net.JoinHostPort(addr, port), nil
}
