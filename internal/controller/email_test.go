package controller

import (
	"context"
	"errors"
	"testing"

	api "github.com/lthms/matrix-controller/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type fakeEmailMatrix struct {
	bindings                 map[string]string
	members                  map[string]int
	lookupFails, inviteFails bool
}

func (m *fakeEmailMatrix) EnsureManagedRoom(context.Context, string, string, string, string, string, string, bool) (string, string, error) {
	return "!room:test", "#alias:test", nil
}
func (m *fakeEmailMatrix) ResolveEmail(_ context.Context, email string) (string, error) {
	if m.lookupFails {
		return "", errors.New("lookup unavailable")
	}
	return m.bindings[email], nil
}
func (m *fakeEmailMatrix) InviteHuman(_ context.Context, user, _ string, level int) error {
	m.members[user] = level
	if m.inviteFails {
		return errors.New("invitation response lost")
	}
	return nil
}
func (m *fakeEmailMatrix) RemoveHuman(_ context.Context, user, _ string) error {
	delete(m.members, user)
	return nil
}
func TestEmailJournalCleansUpFailedInvitationAndPreservesUnlistedMembers(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	_ = api.AddToScheme(scheme)
	room := &api.MatrixRoom{ObjectMeta: metav1.ObjectMeta{Name: "room", Namespace: "test", UID: "uid", Finalizers: []string{RoomFinalizer}}, Spec: api.MatrixRoomSpec{DisplayName: "Room", Members: []api.RoomMember{{Email: "alice@example.test", Role: api.RoleModerator}}}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&api.MatrixRoom{}).WithObjects(room).Build()
	m := &fakeEmailMatrix{bindings: map[string]string{"alice@example.test": "@alice:test"}, members: map[string]int{"@outside:test": 0}, inviteFails: true}
	r := &RoomReconciler{Client: c, Matrix: m}
	q := ctrl.Request{NamespacedName: types.NamespacedName{Name: room.Name, Namespace: room.Namespace}}
	if _, err := r.Reconcile(ctx, q); err == nil {
		t.Fatal("expected invitation failure")
	}
	if err := c.Get(ctx, q.NamespacedName, room); err != nil {
		t.Fatal(err)
	}
	if len(room.Status.ManagedHumans) != 1 {
		t.Fatal("invitation was not journaled")
	}
	// An outage leaves existing grants unchanged; it does not guess another ID.
	m.inviteFails, m.lookupFails = false, true
	if _, err := r.Reconcile(ctx, q); err == nil {
		t.Fatal("expected lookup failure")
	}
	if m.members["@alice:test"] != 50 {
		t.Fatal("lookup failure changed the existing grant")
	}
	if err := c.Get(ctx, q.NamespacedName, room); err != nil {
		t.Fatal(err)
	}
	room.Spec.Members = nil
	if err := c.Update(ctx, room); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, q); err != nil {
		t.Fatal(err)
	}
	if len(m.members) != 1 {
		t.Fatal("managed invitation not cleaned up or outsider removed")
	}
	if _, ok := m.members["@outside:test"]; !ok {
		t.Fatal("removed an unlisted member")
	}
}
func TestEmailAliasesCannotDeclareConflictingRolesForSameAccount(t *testing.T) {
	r := &RoomReconciler{Matrix: &fakeEmailMatrix{bindings: map[string]string{"alice@example.test": "@alice:test", "alias@example.test": "@alice:test"}}}
	room := &api.MatrixRoom{Spec: api.MatrixRoomSpec{Members: []api.RoomMember{{Email: "alice@example.test", Role: api.RoleMember}, {Email: "alias@example.test", Role: api.RoleModerator}}}}
	if err := r.syncHumans(context.Background(), room); err == nil {
		t.Fatal("accepted ambiguous duplicate account")
	}
}

func (m *fakeEmailMatrix) VerifyRoomDeletion(context.Context, string, string, string) (string, error) {
	return "!room:test", nil
}
func (m *fakeEmailMatrix) DeleteRoom(context.Context, string) (bool, error) {
	m.members = nil
	return true, nil
}
