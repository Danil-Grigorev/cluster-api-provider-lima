package main

import (
	"os"

	"github.com/kardianos/service"
)

// agentDaemon is the service.Interface handed to kardianos/service. The agent
// is only registered with the host service manager, never run through the
// library, so the callbacks are never invoked.
type agentDaemon struct{}

// Start satisfies service.Interface.
func (agentDaemon) Start(service.Service) error { return nil }

// Stop satisfies service.Interface.
func (agentDaemon) Stop(service.Service) error { return nil }

// dropRegistration stops and removes an existing service registration,
// tolerating its absence.
func dropRegistration(svc service.Service, path string) {
	if _, err := os.Stat(path); err != nil {
		return
	}

	_ = svc.Stop()
	_ = os.Remove(path)
}
