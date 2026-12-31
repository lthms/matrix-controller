package controller

import (
	"context"
	"errors"
	"fmt"
	"testing"

	api "github.com/lthms/matrix-controller/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type fakeMatrix struct {
	issued, revoked, accounts int
	token                     string
	rooms                     map[string]int
	roomError                 bool
	available                 bool
}

func (m *fakeMatrix) EnsureAccount(context.Context, string, string) error { m.accounts++; return nil }
func (m *fakeMatrix) TokenValid(_ context.Context, _ string, token string) (bool, error) {
	if !m.available {
		return false, errors.New("service unavailable")
	}
	return token == m.token, nil
}
func (m *fakeMatrix) Revoke(context.Context, string) error { m.revoked++; m.token = ""; return nil }
func (m *fakeMatrix) Issue(context.Context, string) (string, error) {
	m.issued++
	m.token = fmt.Sprintf("dummy-%d", m.issued)
	return m.token, nil
}
func (m *fakeMatrix) SetRoom(_ context.Context, _ string, room string, level int) error {
	m.rooms[room] = level
	if m.roomError {
		return errors.New("room update interrupted")
	}
	return nil
}
func (m *fakeMatrix) RemoveRoom(_ context.Context, _ string, room string) error {
	delete(m.rooms, room)
	return nil
}
func setup(t *testing.T) (*Reconciler, *fakeMatrix, ctrl.Request) {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = api.AddToScheme(scheme)
	obj := &api.MatrixIdentity{ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "test", UID: "unique-uid", Finalizers: []string{Finalizer}}, Spec: api.MatrixIdentitySpec{DisplayName: "Test agent", SecretName: "agent-matrix", Rooms: []api.Room{{ID: "!one:test", Role: api.RoleMember}}}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&api.MatrixIdentity{}).WithObjects(obj).Build()
	m := &fakeMatrix{rooms: map[string]int{}, available: true}
	return &Reconciler{Client: c, Matrix: m, ServerName: "test", PublicURL: "https://matrix.test"}, m, ctrl.Request{NamespacedName: types.NamespacedName{Name: "agent", Namespace: "test"}}
}
func run(t *testing.T, r *Reconciler, q ctrl.Request) {
	t.Helper()
	if _, e := r.Reconcile(context.Background(), q); e != nil {
		t.Fatal(e)
	}
}
func identity(t *testing.T, r *Reconciler, q ctrl.Request) *api.MatrixIdentity {
	t.Helper()
	o := new(api.MatrixIdentity)
	if e := r.Get(context.Background(), q.NamespacedName, o); e != nil {
		t.Fatal(e)
	}
	return o
}
func secret(t *testing.T, r *Reconciler) *corev1.Secret {
	t.Helper()
	s := new(corev1.Secret)
	if e := r.Get(context.Background(), types.NamespacedName{Namespace: "test", Name: "agent-matrix"}, s); e != nil {
		t.Fatal(e)
	}
	return s
}
func TestStableTokenRotationAndRecovery(t *testing.T) {
	ctx := context.Background()
	r, m, q := setup(t)
	run(t, r, q)
	first := string(secret(t, r).Data["ACCESS_TOKEN"])
	// Recreating the reconciler models a restart: state is in Kubernetes/Matrix.
	restarted := *r
	run(t, &restarted, q)
	if m.issued != 1 || string(secret(t, r).Data["ACCESS_TOKEN"]) != first {
		t.Fatal("normal reconciliation rotated credentials")
	}
	o := identity(t, r, q)
	o.Spec.CredentialRevision++
	if e := r.Update(ctx, o); e != nil {
		t.Fatal(e)
	}
	run(t, r, q)
	if m.issued != 2 || m.revoked != 2 {
		t.Fatal("explicit rotation did not revoke and replace")
	}
	if e := r.Delete(ctx, secret(t, r)); e != nil {
		t.Fatal(e)
	}
	run(t, r, q)
	if m.issued != 3 || m.revoked != 3 {
		t.Fatal("missing Secret recovery did not revoke old sessions")
	}
}
func TestForeignSecretFailsBeforeMatrixChanges(t *testing.T) {
	r, m, q := setup(t)
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "agent-matrix", Namespace: "test"}, Data: map[string][]byte{"ACCESS_TOKEN": []byte("foreign")}}
	if e := r.Create(context.Background(), s); e != nil {
		t.Fatal(e)
	}
	if _, e := r.Reconcile(context.Background(), q); e == nil {
		t.Fatal("expected owner conflict")
	}
	if m.accounts != 0 || m.issued != 0 || string(secret(t, r).Data["ACCESS_TOKEN"]) != "foreign" {
		t.Fatal("foreign Secret was touched")
	}
}
func TestRoomJournalSurvivesInterruptedUpdate(t *testing.T) {
	ctx := context.Background()
	r, m, q := setup(t)
	m.roomError = true
	if _, e := r.Reconcile(ctx, q); e == nil {
		t.Fatal("expected interrupted room update")
	}
	o := identity(t, r, q)
	if len(o.Status.ManagedRooms) != 1 {
		t.Fatal("missing room journal")
	}
	o.Spec.Rooms = nil
	if e := r.Update(ctx, o); e != nil {
		t.Fatal(e)
	}
	m.roomError = false
	run(t, r, q)
	if len(m.rooms) != 0 {
		t.Fatal("partial room update was not cleaned up")
	}
}
func TestDeletionRevokesBeforeSecretRemoval(t *testing.T) {
	ctx := context.Background()
	r, m, q := setup(t)
	run(t, r, q)
	o := identity(t, r, q)
	if e := r.Delete(ctx, o); e != nil {
		t.Fatal(e)
	}
	run(t, r, q)
	if m.token != "" || len(m.rooms) != 0 {
		t.Fatal("access was not removed")
	}
	e := r.Get(ctx, types.NamespacedName{Name: "agent-matrix", Namespace: "test"}, new(corev1.Secret))
	if !apierrors.IsNotFound(e) {
		t.Fatal("credential Secret remains")
	}
}
func TestMatrixOutageDoesNotRotateWorkingCredentials(t *testing.T) {
	r, m, q := setup(t)
	run(t, r, q)
	m.available = false
	if _, e := r.Reconcile(context.Background(), q); e == nil {
		t.Fatal("expected unavailable error")
	}
	if m.issued != 1 || m.revoked != 1 {
		t.Fatal("outage triggered rotation")
	}
}

type failingSecretClient struct{ client.Client }

func (c failingSecretClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if _, ok := obj.(*corev1.Secret); ok {
		return errors.New("injected write failure")
	}
	return c.Client.Create(ctx, obj, opts...)
}
func TestFailedSecretPublicationRevokesAndRetries(t *testing.T) {
	r, m, q := setup(t)
	real := r.Client
	r.Client = failingSecretClient{real}
	if _, e := r.Reconcile(context.Background(), q); e == nil {
		t.Fatal("expected Secret failure")
	}
	if m.token != "" {
		t.Fatal("unpublished credential was not revoked")
	}
	r.Client = real
	run(t, r, q)
	if m.issued != 2 || m.revoked != 3 {
		t.Fatal("failed publication did not recover")
	}
}
