/*
Copyright 2024.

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
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"go.uber.org/zap/zapcore"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"
	"k8s.io/klog/v2"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/cli"
	"nebius.ai/slurm-operator/internal/controller/soperatorchecks"
	"nebius.ai/slurm-operator/internal/controllerconfig"
	"nebius.ai/slurm-operator/internal/controllersenabled"
	"nebius.ai/slurm-operator/internal/kubeletclient"
	metricsopts "nebius.ai/slurm-operator/internal/metrics"
	"nebius.ai/slurm-operator/internal/slurmapi"

	kruisev1b1 "github.com/openkruise/kruise-api/apps/v1beta1"
	//+kubebuilder:scaffold:imports
)

var (
	scheme = runtime.NewScheme()
)

func init() {
	//+kubebuilder:scaffold:scheme

	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(slurmv1.AddToScheme(scheme))
	utilruntime.Must(slurmv1alpha1.AddToScheme(scheme))
	utilruntime.Must(kruisev1b1.AddToScheme(scheme))
}

func getZapOpts(logFormat, logLevel string) []zap.Opts {
	var zapOpts []zap.Opts

	// Configure log format
	if logFormat == "json" {
		zapOpts = append(zapOpts, zap.UseDevMode(false))
	} else {
		zapOpts = append(zapOpts, zap.UseDevMode(true))
	}

	// Configure log level
	var level zapcore.Level
	switch logLevel {
	case "debug":
		level = zapcore.DebugLevel
	case "info":
		level = zapcore.InfoLevel
	case "warn":
		level = zapcore.WarnLevel
	case "error":
		level = zapcore.ErrorLevel
	case "dpanic":
		level = zapcore.DPanicLevel
	case "panic":
		level = zapcore.PanicLevel
	case "fatal":
		level = zapcore.FatalLevel
	default:
		level = zapcore.InfoLevel
	}
	zapOpts = append(zapOpts, zap.Level(level))
	return zapOpts
}

func main() {
	var (
		metricsAddr                 string
		enableLeaderElection        bool
		probeAddr                   string
		secureMetrics               bool
		enableHTTP2                 bool
		logFormat                   string
		logLevel                    string
		enabledNodeReplacement      bool
		deleteNotReadyNodes         bool
		notReadyTimeout             time.Duration
		maintenanceConditionTypes   string
		maintenanceIgnoreNodeLabels string
		controllersFlag             string

		requeueAfterSlurmNodes                 time.Duration
		requeueAfterActiveCheck                time.Duration
		requeueAfterActiveCheckJob             time.Duration
		requeueAfterPodEphemeralStorageCheck   time.Duration
		maxConcurrency                         int
		maxConcurrencyPodEphemeralStorageCheck int
		cacheSyncTimeout                       time.Duration
		ephemeralStorageThreshold              float64
		ephemeralStorageResumeThreshold        float64

		kubeletPort                  int
		kubeletTimeout               time.Duration
		kubeletMaxIdleConns          int
		kubeletInsecureSkipTLSVerify bool
		kubeletCAFile                string
		kubeletTLSServerName         string
	)

	var watchNsCacheByName = make(map[string]cache.Config)

	ns := os.Getenv("SLURM_OPERATOR_WATCH_NAMESPACES")
	if ns != "" && ns != "*" {
		watchNsCacheByName = make(map[string]cache.Config)
		watchNsCacheByName[ns] = cache.Config{}
	}

	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metric endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", false,
		"If set the metrics endpoint is served securely")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	flag.StringVar(&logFormat, "log-format", "json", "Log format: plain or json")
	flag.StringVar(&logLevel, "log-level", "debug", "Log level: debug, info, warn, error, dpanic, panic, fatal")
	flag.DurationVar(&requeueAfterSlurmNodes, "requeue-after-slurm-nodes", 3*time.Minute, "The duration after which SlurmNodesController will be requeued for reconciliation.")
	flag.DurationVar(&requeueAfterActiveCheck, "requeue-after-activecheck", 10*time.Second, "The duration after which ActiveCheck will be requeued for reconciliation.")
	flag.DurationVar(&requeueAfterActiveCheckJob, "requeue-after-activecheckjob", time.Minute, "The duration after which ActiveCheckJob will be requeued for reconciliation.")
	flag.DurationVar(&requeueAfterPodEphemeralStorageCheck, "requeue-after-pod-ephemeral-storage-check", time.Minute, "The duration after which Pod Ephemeral Storage Check will be requeued for reconciliation.")
	flag.IntVar(&maxConcurrency, "max-concurrent-reconciles", 1, "Configures number of concurrent reconciles. It should improve performance for clusters with many objects.")
	flag.IntVar(&maxConcurrencyPodEphemeralStorageCheck, "pod-ephemeral-max-concurrent-reconciles", 50, "Configures number of concurrent reconciles for Pod Ephemeral Storage Check. It should improve performance for clusters with many pods.")
	flag.DurationVar(&cacheSyncTimeout, "cache-sync-timeout", 2*time.Minute, "The maximum duration allowed for caching sync")
	flag.BoolVar(&enabledNodeReplacement, "enable-node-replacement", true, "Enable node replacement controller")
	flag.DurationVar(&notReadyTimeout, "not-ready-timeout", 15*time.Minute, "The timeout after which a NotReady node will be deleted. Nodes can be NotReady for more than 10 minutes when GPU operator is starting.")
	flag.BoolVar(&deleteNotReadyNodes, "delete-not-ready-nodes", true, "If set, NotReady nodes will be deleted after the not-ready timeout is reached. If false, they will be marked as NotReady but not deleted.")
	flag.Float64Var(&ephemeralStorageThreshold, "ephemeral-storage-threshold", 85.0, "The threshold percentage for ephemeral storage usage warnings (default 85%)")
	flag.Float64Var(&ephemeralStorageResumeThreshold, "ephemeral-storage-resume-threshold", 80.0, "The threshold percentage below which a drained node is resumed (default 80%). Must be less than ephemeral-storage-threshold to avoid flapping.")
	flag.StringVar(&maintenanceConditionTypes, "maintenance-condition-type", soperatorchecks.DefaultMaintenanceConditionTypes().String(), "Comma-separated list of node condition types that report scheduled maintenance. Maintenance is scheduled while any of them is True.")
	flag.StringVar(&maintenanceIgnoreNodeLabels, "maintenance-ignore-node-labels", os.Getenv("MAINTENANCE_IGNORE_NODE_LABELS"), "Comma-separated list of node label key=value pairs to ignore during maintenance (e.g., 'env=prod,tier=critical')")
	flag.IntVar(&kubeletPort, "kubelet-port", kubeletclient.DefaultPort, "The kubelet port used for pod ephemeral storage stats on nodes that do not advertise a kubelet endpoint.")
	flag.DurationVar(&kubeletTimeout, "kubelet-request-timeout", 10*time.Second, "The timeout for a single kubelet stats request. Kubelet builds the summary from cAdvisor, which is slow on busy nodes.")
	flag.IntVar(&kubeletMaxIdleConns, "kubelet-max-idle-conns", 1024, "The maximum number of pooled kubelet connections. One connection is kept per node, so values below the node count make most requests pay a fresh TLS handshake.")
	flag.BoolVar(&kubeletInsecureSkipTLSVerify, "kubelet-insecure-skip-tls-verify", true, "If set, the kubelet serving certificate is not verified. Kubelet serving certificates are self-signed unless the cluster enables serverTLSBootstrap.")
	flag.StringVar(&kubeletCAFile, "kubelet-ca-file", "", "The CA bundle used to verify kubelet serving certificates. Only used when kubelet-insecure-skip-tls-verify is false.")
	flag.StringVar(&kubeletTLSServerName, "kubelet-tls-server-name", "", "The server name used to verify kubelet serving certificates. Only used when kubelet-insecure-skip-tls-verify is false.")
	flag.StringVar(&controllersFlag, "controllers", "", "A comma-separated list of controllers to enable or disable. Use '*' for all, and '-name' to disable. Overrides SLURM_OPERATOR_CONTROLLERS if set.")
	flag.Parse()

	opts := getZapOpts(logFormat, logLevel)
	zapLogger := zap.New(opts...)
	ctrl.SetLogger(zapLogger)

	// Configure klog to use the same logger as controller-runtime
	// This ensures that leader election logs are in the same format
	klog.SetLogger(zapLogger.WithName("klog"))

	setupLog := ctrl.Log.WithName("setup")
	controllersSpec := os.Getenv("SLURM_OPERATOR_CONTROLLERS")
	controllersSource := "env"
	if controllersFlag != "" {
		controllersSpec = controllersFlag
		controllersSource = "flag"
	}
	availableControllers := []string{
		"slurmapiclients",
		"slurmnodes",
		"k8snodes",
		"activecheck",
		"activecheckjob",
		"serviceaccount",
		"podephemeralstoragecheck",
	}
	controllersSet, err := controllersenabled.New(
		controllersSpec,
		availableControllers,
	)
	if err != nil {
		cli.Fail(setupLog, err, "unable to parse SLURM_OPERATOR_CONTROLLERS")
	}
	if controllersSpec != "" {
		for _, name := range availableControllers {
			if !controllersSet.Enabled(name) {
				setupLog.Info("controller disabled", "controller", name, "source", controllersSource)
			}
		}
	}

	parsedMaintenanceConditionTypes, err := soperatorchecks.ParseMaintenanceConditionTypes(maintenanceConditionTypes)
	if err != nil {
		cli.Fail(setupLog, err, "invalid maintenance-condition-type")
	}

	// Validate ephemeral storage threshold
	if ephemeralStorageThreshold < 0 || ephemeralStorageThreshold > 100 {
		cli.Fail(setupLog, errors.New("invalid threshold"), fmt.Sprintf("ephemeral-storage-threshold must be between 0 and 100, got: %.2f", ephemeralStorageThreshold))
	}
	if ephemeralStorageResumeThreshold < 0 || ephemeralStorageResumeThreshold > 100 {
		cli.Fail(setupLog, errors.New("invalid threshold"), fmt.Sprintf("ephemeral-storage-resume-threshold must be between 0 and 100, got: %.2f", ephemeralStorageResumeThreshold))
	}
	if ephemeralStorageResumeThreshold >= ephemeralStorageThreshold {
		cli.Fail(setupLog, errors.New("invalid threshold"), fmt.Sprintf("ephemeral-storage-resume-threshold (%.2f) must be less than ephemeral-storage-threshold (%.2f)", ephemeralStorageResumeThreshold, ephemeralStorageThreshold))
	}

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("disabling http/2")
		c.NextProtos = []string{"http/1.1"}
	}

	tlsOpts := []func(*tls.Config){}
	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	webhookServer := webhook.NewServer(webhook.Options{
		TLSOpts: tlsOpts,
	})

	config := ctrl.GetConfigOrDie()
	metricsopts.InstrumentRESTConfig(config)
	mgr, err := ctrl.NewManager(config, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsopts.ServerOptions(metricsAddr, secureMetrics, tlsOpts),
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "a22156dp.nebius.ai",
		// LeaderElectionReleaseOnCancel defines if the leader should step down voluntarily
		// when the Manager ends. This requires the binary to immediately end when the
		// Manager is stopped, otherwise, this setting is unsafe. Setting this significantly
		// speeds up voluntary leader transitions as the new leader don't have to wait
		// LeaseDuration time first.
		//
		// In the default scaffold provided, the program ends immediately after
		// the manager stops, so would be fine to enable this option. However,
		// if you are doing or is intended to do any operation such as perform cleanups
		// after the manager stops then its usage might be unsafe.
		// LeaderElectionReleaseOnCancel: true,
		Cache: cache.Options{
			DefaultNamespaces: watchNsCacheByName,
			ByObject:          controllerconfig.CacheByObject(controllerconfig.IgnoredSecretTypesFromEnv(), setupLog),
		},
	})
	if err != nil {
		cli.Fail(setupLog, err, "unable to start manager")
	}

	ctx := ctrl.SetupSignalHandler()

	// Index pods by node name. This is used to list and evict pods from a specific node.
	if err = mgr.GetFieldIndexer().IndexField(ctx, &corev1.Pod{}, "spec.nodeName", func(rawObj client.Object) []string {
		pod := rawObj.(*corev1.Pod)
		return []string{pod.Spec.NodeName}
	}); err != nil {
		cli.Fail(setupLog, err, "unable to setup index field")
	}

	slurmAPIClients := slurmapi.NewClientSet(ctx)

	if controllersSet.Enabled("slurmapiclients") {
		if err = soperatorchecks.NewSlurmAPIClientsController(
			mgr.GetClient(),
			mgr.GetScheme(),
			mgr.GetEventRecorderFor(soperatorchecks.SlurmAPIClientsControllerName),
			slurmAPIClients,
			nil,
		).SetupWithManager(mgr, maxConcurrency, cacheSyncTimeout); err != nil {
			cli.Fail(setupLog, err, "unable to create slurm api clients controller", "controller", soperatorchecks.SlurmAPIClientsControllerName)
		}
	}
	if controllersSet.Enabled("slurmnodes") {
		if err = soperatorchecks.NewSlurmNodesController(
			mgr.GetClient(),
			mgr.GetScheme(),
			mgr.GetEventRecorderFor(soperatorchecks.SlurmNodesControllerName),
			slurmAPIClients,
			requeueAfterSlurmNodes,
			enabledNodeReplacement,
			mgr.GetAPIReader(),
			parsedMaintenanceConditionTypes,
		).SetupWithManager(mgr, maxConcurrency, cacheSyncTimeout); err != nil {
			cli.Fail(setupLog, err, "unable to create slurm nodes controller", "controller", soperatorchecks.SlurmNodesControllerName)
		}
	}
	if controllersSet.Enabled("k8snodes") {
		if err = soperatorchecks.NewK8SNodesController(
			mgr.GetClient(),
			mgr.GetScheme(),
			mgr.GetEventRecorderFor(soperatorchecks.K8SNodesControllerName),
			notReadyTimeout,
			deleteNotReadyNodes,
			parsedMaintenanceConditionTypes,
			maintenanceIgnoreNodeLabels,
		).SetupWithManager(mgr, maxConcurrency, cacheSyncTimeout); err != nil {
			cli.Fail(setupLog, err, "unable to create k8s nodes controller", "controller", soperatorchecks.K8SNodesControllerName)
		}
	}
	if controllersSet.Enabled("activecheck") {
		if err = soperatorchecks.NewActiveCheckController(
			mgr.GetClient(),
			mgr.GetScheme(),
			mgr.GetEventRecorderFor(soperatorchecks.SlurmActiveCheckControllerName),
			requeueAfterActiveCheck,
		).SetupWithManager(mgr, maxConcurrency, cacheSyncTimeout); err != nil {
			cli.Fail(setupLog, err, "unable to create activecheck controller", "controller", "ActiveCheck")
		}
	}
	if controllersSet.Enabled("activecheckjob") {
		if err = soperatorchecks.NewActiveCheckJobController(
			mgr.GetClient(),
			mgr.GetScheme(),
			mgr.GetEventRecorderFor(soperatorchecks.SlurmActiveCheckJobControllerName),
			slurmAPIClients,
			requeueAfterActiveCheckJob,
		).SetupWithManager(mgr, maxConcurrency, cacheSyncTimeout); err != nil {
			cli.Fail(setupLog, err, "unable to create activecheckjob controller", "controller", "ActiveCheckJob")
		}
	}
	if controllersSet.Enabled("serviceaccount") {
		if err = soperatorchecks.NewServiceAccountController(
			mgr.GetClient(),
			mgr.GetScheme(),
			mgr.GetEventRecorderFor(soperatorchecks.SlurmChecksServiceAccountControllerName),
		).SetupWithManager(mgr, maxConcurrency, cacheSyncTimeout); err != nil {
			cli.Fail(setupLog, err, "unable to create soperatorchecks serviceaccount controller", "controller", "ServiceAccount")
		}
	}
	if controllersSet.Enabled("podephemeralstoragecheck") {
		podEphemeralStorageCheck, err := soperatorchecks.NewPodEphemeralStorageCheck(
			mgr.GetClient(),
			mgr.GetScheme(),
			mgr.GetEventRecorderFor(soperatorchecks.PodEphemeralStorageCheckName),
			config,
			requeueAfterPodEphemeralStorageCheck,
			ephemeralStorageThreshold,
			ephemeralStorageResumeThreshold,
			slurmAPIClients,
			kubeletclient.Config{
				Port:                  int32(kubeletPort),
				Timeout:               kubeletTimeout,
				MaxIdleConns:          kubeletMaxIdleConns,
				InsecureSkipTLSVerify: kubeletInsecureSkipTLSVerify,
				CAFile:                kubeletCAFile,
				TLSServerName:         kubeletTLSServerName,
			},
		)
		if err != nil {
			cli.Fail(setupLog, err, "unable to create pod ephemeral storage check", "controller", "PodEphemeralStorageCheck")
		}
		if err = podEphemeralStorageCheck.SetupWithManager(mgr, maxConcurrencyPodEphemeralStorageCheck, cacheSyncTimeout); err != nil {
			cli.Fail(setupLog, err, "unable to setup pod ephemeral storage check", "controller", "PodEphemeralStorageCheck")
		}
	}

	//+kubebuilder:scaffold:builder

	if err = mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		cli.Fail(setupLog, err, "unable to set up health check")
	}
	if err = mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		cli.Fail(setupLog, err, "unable to set up ready check")
	}

	setupLog.Info("starting manager")
	if err = mgr.Start(ctx); err != nil {
		cli.Fail(setupLog, err, "unable to start manager")
	}
}
