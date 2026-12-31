package controller

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	api "github.com/lthms/matrix-controller/api/v1alpha1"
	matrixapi "github.com/lthms/matrix-controller/internal/matrix"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// Runs against disposable Kubernetes API/etcd and Synapse, never a kubeconfig.
func TestIntegration(t *testing.T) {
	url := os.Getenv("MATRIX_TEST_URL")
	if url == "" || os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("set MATRIX_TEST_URL and KUBEBUILDER_ASSETS for disposable integration tests")
	}
	if url != "http://127.0.0.1:18009" {
		t.Fatal("integration tests require the disposable loopback Synapse")
	}
	ctx := context.Background()
	env := &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join("..", "..", "charts", "matrix-controller", "crds")}, ErrorIfCRDPathMissing: true}
	cfg, e := env.Start()
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if e := env.Stop(); e != nil {
			t.Error(e)
		}
	})
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = api.AddToScheme(scheme)
	c, e := client.New(cfg, client.Options{Scheme: scheme})
	if e != nil {
		t.Fatal(e)
	}
	if e = c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test"}}); e != nil {
		t.Fatal(e)
	}
	m := &matrixapi.Client{URL: url, ServerName: "identity.test", Token: "disposable-appservice-token", Sender: "@bot_controller:identity.test"}
	r := &Reconciler{Client: c, Matrix: m, ServerName: m.ServerName, PublicURL: url}
	obj := &api.MatrixIdentity{ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "test"}, Spec: api.MatrixIdentitySpec{DisplayName: "Go integration agent", SecretName: "agent-matrix"}}
	if e = c.Create(ctx, obj); e != nil {
		t.Fatal(e)
	}
	q := ctrl.Request{NamespacedName: types.NamespacedName{Name: obj.Name, Namespace: obj.Namespace}}
	run(t, r, q)
	run(t, r, q)
	original := string(secret(t, r).Data["ACCESS_TOKEN"])
	user := identity(t, r, q).Status.UserID
	valid, e := m.TokenValid(ctx, user, original)
	if e != nil || !valid {
		t.Fatalf("initial token invalid: %v", e)
	}
	// The same name in another namespace creates an independent account and Secret.
	if e = c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other-workload"}}); e != nil {
		t.Fatal(e)
	}
	other := &api.MatrixIdentity{ObjectMeta: metav1.ObjectMeta{Name: obj.Name, Namespace: "other-workload"}, Spec: obj.Spec}
	if e = c.Create(ctx, other); e != nil {
		t.Fatal(e)
	}
	otherRequest := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(other)}
	run(t, r, otherRequest)
	run(t, r, otherRequest)
	other = identity(t, r, otherRequest)
	otherSecret := new(corev1.Secret)
	if e = c.Get(ctx, types.NamespacedName{Namespace: other.Namespace, Name: other.Spec.SecretName}, otherSecret); e != nil {
		t.Fatal(e)
	}
	otherToken := string(otherSecret.Data["ACCESS_TOKEN"])
	if other.Status.UserID == user || otherToken == original {
		t.Fatal("namespaces share a Matrix identity or token")
	}
	if valid, err := m.TokenValid(ctx, other.Status.UserID, otherToken); err != nil || !valid {
		t.Fatal("second namespace token is invalid")
	}
	if e = c.Delete(ctx, other); e != nil {
		t.Fatal(e)
	}
	run(t, r, otherRequest)
	if valid, err := m.TokenValid(ctx, user, original); err != nil || !valid {
		t.Fatal("deleting another namespace identity affected the first")
	}
	// Actual apiserver enforces immutable secret destination.
	o := identity(t, r, q)
	o.Spec.SecretName = "different"
	if e = c.Update(ctx, o); e == nil {
		t.Fatal("CRD allowed changing secretName")
	}
	// Reject unsupported or missing roles before any Matrix operation.
	for _, role := range []api.RoomRole{"admin", "", "50"} {
		o = identity(t, r, q)
		o.Spec.Rooms = []api.Room{{ID: "!invalid:identity.test", Role: role}}
		if e = c.Update(ctx, o); e == nil {
			t.Fatalf("CRD allowed unsupported role %q", role)
		}
	}
	// The application-service sender owns this disposable room.
	owner, e := mautrix.NewClient(url, id.UserID(m.Sender), m.Token)
	if e != nil {
		t.Fatal(e)
	}
	owner.SetAppServiceUserID = true
	room, e := owner.CreateRoom(ctx, &mautrix.ReqCreateRoom{Name: "Go controller integration", Preset: "private_chat"})
	if e != nil {
		t.Fatal("cannot create test room")
	}
	o = identity(t, r, q)
	o.Spec.Rooms = []api.Room{{ID: string(room.RoomID), Role: api.RoleModerator}}
	if e = c.Update(ctx, o); e != nil {
		t.Fatal(e)
	}
	run(t, r, q)
	worker, e := mautrix.NewClient(url, id.UserID(user), original)
	if e != nil {
		t.Fatal(e)
	}
	joined, e := worker.JoinedRooms(ctx)
	if e != nil || len(joined.JoinedRooms) != 1 {
		t.Fatal("managed room not joined")
	}
	if _, e = worker.SendStateEvent(ctx, room.RoomID, event.StateTopic, "", &event.TopicEventContent{Topic: "Allowed"}); e != nil {
		t.Fatal("assigned role cannot set topic")
	}
	o = identity(t, r, q)
	o.Spec.Rooms[0].Role = api.RoleMember
	if e = c.Update(ctx, o); e != nil {
		t.Fatal(e)
	}
	run(t, r, q)
	if _, e = worker.SendStateEvent(ctx, room.RoomID, event.StateTopic, "", &event.TopicEventContent{Topic: "Denied"}); e == nil {
		t.Fatal("lowering role did not remove topic permission")
	}
	run(t, r, q)
	if string(secret(t, r).Data["ACCESS_TOKEN"]) != original {
		t.Fatal("reconciliation rotated token")
	}
	o = identity(t, r, q)
	o.Spec.CredentialRevision++
	if e = c.Update(ctx, o); e != nil {
		t.Fatal(e)
	}
	run(t, r, q)
	valid, e = m.TokenValid(ctx, user, original)
	if e != nil || valid {
		t.Fatal("rotation did not revoke previous token")
	}
	if e = c.Delete(ctx, secret(t, r)); e != nil {
		t.Fatal(e)
	}
	run(t, r, q)
	recovered := string(secret(t, r).Data["ACCESS_TOKEN"])
	valid, e = m.TokenValid(ctx, user, recovered)
	if e != nil || !valid {
		t.Fatal("Secret-loss recovery failed")
	}
	o = identity(t, r, q)
	o.Spec.Rooms = nil
	if e = c.Update(ctx, o); e != nil {
		t.Fatal(e)
	}
	run(t, r, q)
	worker.AccessToken = recovered
	joined, e = worker.JoinedRooms(ctx)
	if e != nil || len(joined.JoinedRooms) != 0 {
		t.Fatal("removed room membership remains")
	}
	testEmailMembers(t, r, m)
	testManagedRoom(t, r, m, q, worker)
	o = identity(t, r, q)
	if e = c.Delete(ctx, o); e != nil {
		t.Fatal(e)
	}
	run(t, r, q)
	valid, e = m.TokenValid(ctx, user, recovered)
	if e != nil || valid {
		t.Fatal("deletion did not revoke token")
	}
}
