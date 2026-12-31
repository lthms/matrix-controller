package controller

import (
	"context"
	"testing"

	api "github.com/lthms/matrix-controller/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestNamedMembershipSurvivesInterruptedUpdateAndRoomDeletion(t *testing.T) {
	ctx := context.Background()
	r, m, q := setup(t)
	o := identity(t, r, q)
	o.Spec.Rooms = nil
	if err := r.Update(ctx, o); err != nil {
		t.Fatal(err)
	}
	room := &api.MatrixRoom{ObjectMeta: metav1.ObjectMeta{Name: "engineering", Namespace: "test", UID: "room-uid"}, Spec: api.MatrixRoomSpec{DisplayName: "Engineering", Members: []api.RoomMember{{IdentityRef: "agent", Role: api.RoleModerator}}}, Status: api.MatrixRoomStatus{RoomID: "!managed:test"}}
	if err := r.Create(ctx, room); err != nil {
		t.Fatal(err)
	}
	m.roomError = true
	if _, err := r.Reconcile(ctx, q); err == nil {
		t.Fatal("expected interrupted update")
	}
	if m.rooms[room.Status.RoomID] != 50 {
		t.Fatal("named membership was not resolved")
	}
	if len(identity(t, r, q).Status.ManagedRooms) != 1 {
		t.Fatal("missing named membership journal")
	}
	if err := r.Delete(ctx, room); err != nil {
		t.Fatal(err)
	}
	m.roomError = false
	run(t, r, q)
	if len(m.rooms) != 0 {
		t.Fatal("room deletion did not clean up interrupted membership")
	}
	// Recreating the same Kubernetes name points to a different Matrix room.
	room.ResourceVersion = ""
	room.UID = "new-room-uid"
	room.Status.RoomID = "!new:test"
	if err := r.Create(ctx, room); err != nil {
		t.Fatal(err)
	}
	run(t, r, q)
	if len(m.rooms) != 1 || m.rooms["!new:test"] != 50 {
		t.Fatal("recreated room did not resolve")
	}
	if err := r.Delete(ctx, identity(t, r, q)); err != nil {
		t.Fatal(err)
	}
	run(t, r, q)
	if m.token != "" || len(m.rooms) != 0 {
		t.Fatal("identity deletion retained access to declared room")
	}
}

func TestManagedRoomHasOneMembershipOwner(t *testing.T) {
	ctx := context.Background()
	r, m, q := setup(t)
	room := &api.MatrixRoom{ObjectMeta: metav1.ObjectMeta{Name: "engineering", Namespace: "test"}, Status: api.MatrixRoomStatus{RoomID: "!one:test"}}
	if err := r.Create(ctx, room); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, q); err == nil {
		t.Fatal("accepted duplicate membership ownership")
	}
	if len(m.rooms) != 0 || m.accounts != 0 {
		t.Fatal("conflicting declaration changed Matrix")
	}
}

func TestRoomMembersAreNamespaceLocal(t *testing.T) {
	ctx := context.Background()
	r, m, q := setup(t)
	room := &api.MatrixRoom{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "other"}, Spec: api.MatrixRoomSpec{Members: []api.RoomMember{{IdentityRef: "agent", Role: api.RoleModerator}}}, Status: api.MatrixRoomStatus{RoomID: "!other:test"}}
	if err := r.Create(ctx, room); err != nil {
		t.Fatal(err)
	}
	run(t, r, q)
	if _, ok := m.rooms["!other:test"]; ok {
		t.Fatal("resolved reference across namespaces")
	}
}
