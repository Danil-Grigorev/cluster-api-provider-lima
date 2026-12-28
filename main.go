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
	"fmt"
	"os"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/cluster-api/controllers/clustercache"
	"sigs.k8s.io/cluster-api/controllers/remote"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlcache "sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/spf13/cobra"

	infrav1alpha1 "github.com/Danil-Grigorev/cluster-api-provider-lima/api/v1alpha1"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/cloud/limactl/adapter"
	"github.com/Danil-Grigorev/cluster-api-provider-lima/controllers"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	// +kubebuilder:scaffold:imports
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
	// secretCacheSelector restricts the secret cache to secrets labeled with the cluster name.
	secretCacheSelector labels.Selector
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(infrav1alpha1.AddToScheme(scheme))
	utilruntime.Must(clusterv1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme

	req, err := labels.NewRequirement(clusterv1.ClusterNameLabel, selection.Exists, nil)
	utilruntime.Must(err)

	secretCacheSelector = labels.NewSelector().Add(*req)
}

// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// managerOptions holds the manager command line flags.
type managerOptions struct {
	metricsAddr          string
	enableLeaderElection bool
	probeAddr            string
	watchFilterValue     string
}

func main() {
	opts := &managerOptions{}

	cmd := &cobra.Command{Use: "manager", RunE: func(*cobra.Command, []string) error { return runManager(opts) }}
	cmd.Flags().StringVar(&opts.metricsAddr, "metrics-bind-address", ":8080", "The address the metric endpoint binds to.")
	cmd.Flags().StringVar(&opts.probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	cmd.Flags().StringVar(&opts.watchFilterValue, "watch-filter", "",
		fmt.Sprintf("Label value that the ClusterCache watches to reconcile clusters. Label key is always %s. If unspecified, the ClusterCache watches all clusters.", clusterv1.WatchLabel))
	cmd.Flags().BoolVar(&opts.enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	cmd.AddCommand(newAgentCommand())

	if err := cmd.Execute(); err != nil {
		os.Exit(1)
	}
}

// runManager starts the controllers and the CONNECT proxy. The agent
// socket path and proxy address are fixed constants; the manager pod
// mounts the agent socket (see config/manager/manager.yaml).
func runManager(opts *managerOptions) error {
	ctrl.SetLogger(zap.New(zap.UseDevMode(true)))

	metricsAddr := opts.metricsAddr
	probeAddr := opts.probeAddr
	watchFilterValue := opts.watchFilterValue
	enableLeaderElection := opts.enableLeaderElection
	limaClient := adapter.NewSocket(controllers.AgentSocketPath)

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "5c2a067a.infrastructure.cluster.x-k8s.io",
		Cache: ctrlcache.Options{
			ByObject: map[client.Object]ctrlcache.ByObject{
				&corev1.Secret{}: {Label: secretCacheSelector},
			},
		},
		Client: client.Options{
			Cache: &client.CacheOptions{
				DisableFor: []client.Object{&corev1.Secret{}},
			},
		},
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		return err
	}

	ctx := ctrl.SetupSignalHandler()

	secretClient, err := client.New(mgr.GetConfig(), client.Options{
		HTTPClient: mgr.GetHTTPClient(),
		Cache:      &client.CacheOptions{Reader: mgr.GetCache()},
	})
	if err != nil {
		setupLog.Error(err, "unable to create secret caching client")
		return err
	}

	clusterCache, err := clustercache.SetupWithManager(ctx, mgr, clustercache.Options{
		SecretClient:     secretClient,
		WatchFilterValue: watchFilterValue,
		ClusterFilter: func(cluster *clusterv1.Cluster) bool {
			return cluster.Spec.InfrastructureRef.Kind == infrav1alpha1.LimaClusterKind
		},
		Client: clustercache.ClientOptions{
			UserAgent: remote.DefaultClusterAPIUserAgent("cluster-api-provider-lima"),
		},
	}, controller.Options{})
	if err != nil {
		setupLog.Error(err, "unable to create ClusterCache")
		return err
	}

	if err = (&controllers.LimaVMTemplateReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
		Lima:   controllers.NewLimaClient(limaClient),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "LimaVMTemplate")
		return err
	}

	if err = (&controllers.LimaClusterReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
		Lima:   controllers.NewLimaClient(limaClient),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "LimaCluster")
		return err
	}

	if err = (&controllers.LimaMachineTemplateReconciler{
		Client: mgr.GetClient(),
		Lima:   controllers.NewLimaClient(limaClient),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "LimaMachineTemplate")
		return err
	}

	if err = (&controllers.LimaMachineReconciler{
		Client:       mgr.GetClient(),
		Scheme:       mgr.GetScheme(),
		Lima:         controllers.NewLimaClient(limaClient),
		ClusterCache: clusterCache,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "LimaMachine")
		return err
	}

	if err = (&controllers.WorkloadKubeconfigReconciler{
		Client:   mgr.GetClient(),
		ProxyURL: controllers.DefaultProxyURL,
	}).SetupWithManager(ctx, mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "WorkloadKubeconfig")
		return err
	}

	if err := mgr.Add(&controllers.ConnectProxy{Addr: controllers.DefaultProxyAddr, SocketPath: controllers.AgentSocketPath}); err != nil {
		setupLog.Error(err, "unable to add CONNECT proxy")

		return err
	}
	// +kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		return err
	}

	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		return err
	}

	setupLog.Info("starting manager", "limactl-agent-socket", controllers.AgentSocketPath)

	if err := mgr.Start(ctx); err != nil {
		setupLog.Error(err, "problem running manager")

		return err
	}

	return nil
}
