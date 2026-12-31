package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"sync"

	api "github.com/lthms/matrix-controller/api/v1alpha1"
	"github.com/lthms/matrix-controller/internal/controller"
	"github.com/lthms/matrix-controller/internal/matrix"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metrics "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

func main() {
	var namespace, watchNamespaces, server, url, publicURL, tokenFile, sender, adminTokenFile, humanProvider string
	flag.StringVar(&namespace, "namespace", "", "Controller namespace for leader election")
	flag.StringVar(&watchNamespaces, "watch-namespaces", "", "Comma-separated workload namespaces; defaults to controller namespace")
	flag.StringVar(&server, "server-name", "", "Matrix server name")
	flag.StringVar(&url, "homeserver-url", "", "Internal Matrix service URL")
	flag.StringVar(&publicURL, "public-url", "", "Homeserver URL written to workload Secrets")
	flag.StringVar(&tokenFile, "token-file", "/credentials/as-token", "Application-service token file")
	flag.StringVar(&sender, "sender", "bot_controller", "Application-service sender localpart")
	flag.StringVar(&adminTokenFile, "admin-token-file", "", "Separate admin credential for email lookup and room deletion")
	flag.StringVar(&humanProvider, "human-auth-provider", "oidc-keycloak", "Synapse authentication provider for human accounts")
	flag.Parse()
	if namespace == "" || server == "" || url == "" || publicURL == "" {
		fmt.Fprintln(os.Stderr, "namespace, server-name, homeserver-url and public-url are required")
		os.Exit(1)
	}
	token, e := os.ReadFile(tokenFile)
	if e != nil || len(strings.TrimSpace(string(token))) == 0 {
		fmt.Fprintln(os.Stderr, "cannot read application-service token file")
		os.Exit(1)
	}
	var adminToken []byte
	if adminTokenFile != "" {
		adminToken, e = os.ReadFile(adminTokenFile)
		if e != nil && !os.IsNotExist(e) {
			fmt.Fprintln(os.Stderr, "cannot read admin credential file")
			os.Exit(1)
		}
		if e == nil && len(strings.TrimSpace(string(adminToken))) == 0 {
			fmt.Fprintln(os.Stderr, "admin credential file is empty")
			os.Exit(1)
		}
	}
	ctrl.SetLogger(zap.New())
	scheme := runtime.NewScheme()
	must(corev1.AddToScheme(scheme))
	must(api.AddToScheme(scheme))
	namespaces := map[string]cache.Config{namespace: {}}
	if watchNamespaces != "" {
		namespaces = make(map[string]cache.Config)
		for _, name := range strings.Split(watchNamespaces, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				fmt.Fprintln(os.Stderr, "watch-namespaces must contain namespace names")
				os.Exit(1)
			}
			namespaces[name] = cache.Config{}
		}
	}
	mgr, e := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{Scheme: scheme,
		Cache:          cache.Options{DefaultNamespaces: namespaces},
		Client:         client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}}},
		LeaderElection: true, LeaderElectionID: "matrix-identity-controller", LeaderElectionNamespace: namespace,
		HealthProbeBindAddress: ":8081", Metrics: metrics.Options{BindAddress: "0"}})
	must(e)
	matrixClient := &matrix.Client{URL: url, ServerName: server, Token: strings.TrimSpace(string(token)), Sender: "@" + sender + ":" + server, AdminToken: strings.TrimSpace(string(adminToken)), HumanAuthProvider: humanProvider}
	mutationLock := new(sync.Mutex)
	reconciler := &controller.Reconciler{MutationLock: mutationLock, Client: mgr.GetClient(), Matrix: matrixClient, ServerName: server, PublicURL: publicURL}
	rooms := &controller.RoomReconciler{MutationLock: mutationLock, Client: mgr.GetClient(), Matrix: matrixClient}
	changes := predicate.Or(predicate.GenerationChangedPredicate{}, predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		return e.ObjectOld.GetDeletionTimestamp().IsZero() && !e.ObjectNew.GetDeletionTimestamp().IsZero()
	}})
	roomChanges := predicate.Or(changes, predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		before, a := e.ObjectOld.(*api.MatrixRoom)
		after, b := e.ObjectNew.(*api.MatrixRoom)
		return a && b && before.Status.RoomID != after.Status.RoomID
	}})
	must(ctrl.NewControllerManagedBy(mgr).
		For(&api.MatrixIdentity{}, builder.WithPredicates(changes)).
		Watches(&api.MatrixRoom{}, handler.EnqueueRequestsFromMapFunc(reconciler.RoomChanged), builder.WithPredicates(roomChanges)).
		WithOptions(crcontroller.Options{MaxConcurrentReconciles: 1}).Complete(reconciler))
	must(ctrl.NewControllerManagedBy(mgr).
		For(&api.MatrixRoom{}, builder.WithPredicates(changes)).
		Watches(&api.MatrixIdentity{}, handler.EnqueueRequestsFromMapFunc(rooms.IdentityChanged), builder.WithPredicates(changes)).
		WithOptions(crcontroller.Options{MaxConcurrentReconciles: 1}).Complete(rooms))
	must(mgr.AddHealthzCheck("healthz", healthz.Ping))
	must(mgr.AddReadyzCheck("readyz", healthz.Ping))
	must(mgr.Start(ctrl.SetupSignalHandler()))
}
func must(e error) {
	if e != nil {
		fmt.Fprintln(os.Stderr, "controller startup failed:", e)
		os.Exit(1)
	}
}
