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
	"errors"
	"flag"
	"os"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	infrav1beta1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1beta1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl/adapter"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/controllers"
	// +kubebuilder:scaffold:imports
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(infrav1beta1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme
}

// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

func main() {
	var metricsAddr string
	var enableLeaderElection bool
	var probeAddr string
	var limaAgentEndpoint string
	var limaAgentToken string
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metric endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.StringVar(&limaAgentEndpoint, "lima-agent-endpoint", os.Getenv("LIMA_AGENT_ENDPOINT"),
		"Endpoint of the host-side lima-agent: http(s)://host:port or unix:///path/to.sock. "+
			"Defaults to the LIMA_AGENT_ENDPOINT environment variable.")
	flag.StringVar(&limaAgentToken, "lima-agent-token", os.Getenv("LIMA_AGENT_TOKEN"),
		"Bearer token for the lima-agent. Defaults to the LIMA_AGENT_TOKEN environment variable.")
	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	// The manager manages Lima instances exclusively through the host-side
	// lima-agent; the endpoint is the single integration point.
	if limaAgentEndpoint == "" {
		setupLog.Error(errors.New("no lima-agent endpoint configured"),
			"the manager requires a lima-agent endpoint: set --lima-agent-endpoint or LIMA_AGENT_ENDPOINT "+
				"(e.g. http://host.docker.internal:7788 or unix:///lima-agent/agent.sock)")
		os.Exit(1)
	}
	limaClient := adapter.New(limaAgentEndpoint, limaAgentToken)

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "5c2a067a.infrastructure.x-k8s.io",
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	if err = (&controllers.LimaClusterReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "LimaCluster")
		os.Exit(1)
	}
	if err = (&controllers.LimaMachineReconciler{
		Client:     mgr.GetClient(),
		Scheme:     mgr.GetScheme(),
		LimaClient: limaClient,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "LimaMachine")
		os.Exit(1)
	}
	// +kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager", "lima-agent-endpoint", limaAgentEndpoint)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}
