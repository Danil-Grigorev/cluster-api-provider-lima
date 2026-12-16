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

	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// LimaClient performs the provider's Lima operations against a limactl.Client.
type LimaClient struct {
	client limactl.Client
}

// NewLimaClient returns LimaClient backed by client.
func NewLimaClient(client limactl.Client) *LimaClient {
	return &LimaClient{client: client}
}

// reconcileDeleteInstance deletes the named Lima instance and drops finalizer on obj
// once the instance is really gone; busy deletes requeue.
func (l *LimaClient) reconcileDeleteInstance(ctx context.Context, name, finalizer string, obj client.Object) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	log.Info("Deleting Lima instance", "instance", name)

	if err := l.Delete(ctx, name); err != nil {
		switch {
		case errors.Is(err, limactl.ErrBusy):
			log.Info("Lima instance is busy, requeuing delete", "instance", name, "retryAfter", busyRetryDelay)
			return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
		case errors.Is(err, limactl.ErrNotFound):
			log.Info("Lima instance not found, already deleted", "instance", name)
		default:
			return ctrl.Result{}, err
		}
	}
	// Only drop the finalizer once the instance is really gone, otherwise a host-side delete failure orphans the VM.
	st, err := l.GetStatus(ctx, name)
	if err != nil {
		return ctrl.Result{}, err
	}

	if st.Instance != nil {
		log.Info("Lima instance deletion in progress, requeuing", "instance", name, "retryAfter", busyRetryDelay)
		return ctrl.Result{RequeueAfter: busyRetryDelay}, nil
	}

	controllerutil.RemoveFinalizer(obj, finalizer)

	return ctrl.Result{}, nil
}

// Status fetches the instance status, logging failures. A running instance
// is authoritative even while operation bookkeeping is still in flight or
// settled with an error; not-yet-running instances requeue via
// limactl.ErrBusy and surface failed operations as errors.
func (l *LimaClient) Status(ctx context.Context, name string) (*limactl.InstanceStatus, error) {
	log := log.FromContext(ctx)

	st, err := l.client.GetStatus(ctx, name)
	if err != nil {
		log.Error(err, "Failed to get Lima status", "instance", name)
		return st, err
	}

	switch {
	case limactl.IsRunning(st.Instance):
		return st, nil
	case st.OperationInProgress():
		log.Info("Lima operation in progress, requeuing", "instance", name, "action", st.Operation.Action, "retryAfter", busyRetryDelay)
		return st, limactl.ErrBusy
	case st.Instance == nil:
		return st, nil
	case st.OperationFailed():
		msg := st.OperationErrorMessage()
		log.Error(errors.New(msg), "Lima operation failed", "instance", name, "action", st.Operation.Action)

		return st, fmt.Errorf("get status failed: %s", msg)
	default:
		return st, nil
	}
}

// Start asynchronously starts the instance; busy starts return limactl.ErrBusy.
func (l *LimaClient) Start(ctx context.Context, name string, req limactl.StartRequest) error {
	log := log.FromContext(ctx)
	err := l.client.Start(ctx, name, req)

	if err != nil && errors.Is(err, limactl.ErrBusy) {
		log.Info("Lima instance is busy, requeuing", "instance", name, "retryAfter", busyRetryDelay)
		return limactl.ErrBusy
	}

	return err
}

// Restart asynchronously restarts the instance; busy restarts return limactl.ErrBusy.
func (l *LimaClient) Restart(ctx context.Context, name string) error {
	log := log.FromContext(ctx)
	err := l.client.Restart(ctx, name)
	if err != nil && errors.Is(err, limactl.ErrBusy) {
		log.Info("Lima instance is busy, requeuing", "instance", name, "retryAfter", busyRetryDelay)
		return limactl.ErrBusy
	}
	return err
}

// Update asynchronously edits the instance's config; busy updates return limactl.ErrBusy.
func (l *LimaClient) Update(ctx context.Context, name string, req limactl.StartRequest) error {
	log := log.FromContext(ctx)
	err := l.client.Update(ctx, name, req)
	if err != nil && errors.Is(err, limactl.ErrBusy) {
		log.Info("Lima instance is busy, requeuing", "instance", name, "retryAfter", busyRetryDelay)
		return limactl.ErrBusy
	}
	return err
}

// Prepare asynchronously pre-caches the instance's base images on the
// host; busy prepares return limactl.ErrBusy.
func (l *LimaClient) Prepare(ctx context.Context, name string, req limactl.StartRequest) error {
	log := log.FromContext(ctx)
	err := l.client.Prepare(ctx, name, req)

	if err != nil && errors.Is(err, limactl.ErrBusy) {
		log.Info("Lima instance is busy, requeuing", "instance", name, "retryAfter", busyRetryDelay)
		return limactl.ErrBusy
	}

	return err
}

// Delete asynchronously stops and removes the named instance.
func (l *LimaClient) Delete(ctx context.Context, name string) error {
	return l.client.Delete(ctx, name)
}

// GetStatus returns the instance status or nil when the instance is not on the host.
func (l *LimaClient) GetStatus(ctx context.Context, name string) (*limactl.InstanceStatus, error) {
	return l.client.GetStatus(ctx, name)
}

// WriteLBConfig updates the load balancer config for the LB VM instance.
func (l *LimaClient) WriteLBConfig(ctx context.Context, name, config string) error {
	return l.client.WriteLBConfig(ctx, name, config)
}

// HostDefaults returns the Lima built-in defaults derived from the host.
func (l *LimaClient) HostDefaults(ctx context.Context) (*limactl.HostDefaults, error) {
	return l.client.HostDefaults(ctx)
}
