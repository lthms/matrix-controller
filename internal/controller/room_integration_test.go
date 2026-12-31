package controller

import (
	"context"
	"testing"

	api "github.com/lthms/matrix-controller/api/v1alpha1"
	matrixapi "github.com/lthms/matrix-controller/internal/matrix"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
	ctrl "sigs.k8s.io/controller-runtime"
)

func testManagedRoom(t *testing.T, identities *Reconciler, m *matrixapi.Client, iq ctrl.Request, worker *mautrix.Client) {
	t.Helper()
	ctx := context.Background()
	rooms := &RoomReconciler{Client: identities.Client, Matrix: m}
	obj := &api.MatrixRoom{ObjectMeta: metav1.ObjectMeta{Name: "engineering", Namespace: "test"}, Spec: api.MatrixRoomSpec{DisplayName: "Engineering", Topic: "Initial topic", Members: []api.RoomMember{{IdentityRef: iq.Name, Role: api.RoleMember}}}}
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	must(rooms.Create(ctx, obj))
	rq := ctrl.Request{NamespacedName: types.NamespacedName{Name: obj.Name, Namespace: obj.Namespace}}
	read := func() *api.MatrixRoom {
		t.Helper()
		o := new(api.MatrixRoom)
		must(rooms.Get(ctx, rq.NamespacedName, o))
		return o
	}
	reconcile := func() { t.Helper(); _, e := rooms.Reconcile(ctx, rq); must(e) }
	reconcile()
	reconcile()
	obj = read()
	roomID := id.RoomID(obj.Status.RoomID)
	if obj.Status.RoomAlias != "#"+obj.Name+":identity.test" {
		t.Fatalf("room alias does not use the resource name: %s", obj.Status.RoomAlias)
	}
	// A second resource with the same alias must never adopt the first room.
	if _, _, e := m.EnsureManagedRoom(ctx, "other-resource-uid", obj.Name, "", "Collision", "", "private", false); e == nil {
		t.Fatal("adopted a room through an alias collision")
	}
	if roomID == "" || !meta.IsStatusConditionTrue(obj.Status.Conditions, "Ready") {
		t.Fatal("room not ready")
	}
	run(t, identities, iq)
	membership := func(want bool) {
		t.Helper()
		list, e := worker.JoinedRooms(ctx)
		must(e)
		found := false
		for _, r := range list.JoinedRooms {
			if r == roomID {
				found = true
			}
		}
		if found != want {
			t.Fatalf("managed membership = %v, want %v", found, want)
		}
	}
	membership(true)
	var create map[string]any
	must(worker.StateEvent(ctx, roomID, event.StateCreate, "", &create))
	if create["m.federate"] != false {
		t.Fatal("created federated room")
	}
	var join event.JoinRulesEventContent
	must(worker.StateEvent(ctx, roomID, event.StateJoinRules, "", &join))
	if join.JoinRule != event.JoinRuleInvite {
		t.Fatal("room is not invite-only")
	}
	visibility, e := worker.GetRoomDirectoryVisibility(ctx, roomID)
	must(e)
	if visibility != mautrix.RoomDirectoryVisibilityPrivate {
		t.Fatal("room is publicly listed")
	}
	var history event.HistoryVisibilityEventContent
	must(worker.StateEvent(ctx, roomID, event.StateHistoryVisibility, "", &history))
	if history.HistoryVisibility != event.HistoryVisibilityJoined {
		t.Fatal("history is not limited to joined members")
	}
	// An ordinary account cannot join a private room, but can join after the
	// resource changes to public. Switching back retains existing members.
	outsiderID := "@bot_public_probe:identity.test"
	must(m.EnsureAccount(ctx, outsiderID, "Public join probe"))
	outsiderToken, e := m.Issue(ctx, outsiderID)
	must(e)
	outsider, e := mautrix.NewClient(m.URL, id.UserID(outsiderID), outsiderToken)
	must(e)
	if _, e = outsider.JoinRoomByID(ctx, roomID); e == nil {
		t.Fatal("uninvited account joined a private room")
	}
	obj = read()
	obj.Spec.Visibility = "public"
	must(rooms.Update(ctx, obj))
	reconcile()
	if read().Status.RoomID != string(roomID) {
		t.Fatal("visibility change replaced the room")
	}
	visibility, e = worker.GetRoomDirectoryVisibility(ctx, roomID)
	must(e)
	if visibility != mautrix.RoomDirectoryVisibilityPublic {
		t.Fatal("public room is not listed")
	}
	_, e = outsider.JoinRoomByID(ctx, roomID)
	must(e)
	must(outsider.StateEvent(ctx, roomID, event.StateHistoryVisibility, "", &history))
	if history.HistoryVisibility != event.HistoryVisibilityJoined {
		t.Fatal("public room exposed earlier history")
	}
	var guest event.GuestAccessEventContent
	must(outsider.StateEvent(ctx, roomID, event.StateGuestAccess, "", &guest))
	if guest.GuestAccess != event.GuestAccessForbidden {
		t.Fatal("public room allowed guests")
	}
	obj = read()
	obj.Spec.Visibility = "private"
	must(rooms.Update(ctx, obj))
	reconcile()
	visibility, e = worker.GetRoomDirectoryVisibility(ctx, roomID)
	must(e)
	if visibility != mautrix.RoomDirectoryVisibilityPrivate {
		t.Fatal("private room remains listed")
	}
	joined, e := outsider.JoinedRooms(ctx)
	must(e)
	if len(joined.JoinedRooms) != 1 || joined.JoinedRooms[0] != roomID {
		t.Fatal("visibility change removed an existing member")
	}
	_, e = outsider.LeaveRoom(ctx, roomID)
	must(e)
	if _, e = outsider.JoinRoomByID(ctx, roomID); e == nil {
		t.Fatal("uninvited account rejoined after room became private")
	}
	obj = read()
	invalidVisibility := read()
	invalidVisibility.Spec.Visibility = "world-readable"
	if e = rooms.Update(ctx, invalidVisibility); e == nil {
		t.Fatal("schema allowed unsupported visibility")
	}
	// Schema rejects duplicate members and unknown roles.
	invalid := read()
	invalid.Spec.Members = append(invalid.Spec.Members, invalid.Spec.Members[0])
	if e := rooms.Update(ctx, invalid); e == nil {
		t.Fatal("schema allowed duplicate member references")
	}
	invalid = read()
	invalid.Spec.Members[0].Role = "admin"
	if e := rooms.Update(ctx, invalid); e == nil {
		t.Fatal("schema allowed unsupported room role")
	}
	// Simulate a lost create response/status and a process restart.
	obj.Status = api.MatrixRoomStatus{}
	must(rooms.Status().Update(ctx, obj))
	rooms = &RoomReconciler{Client: identities.Client, Matrix: m}
	reconcile()
	obj = read()
	if obj.Status.RoomID != string(roomID) {
		t.Fatal("status recovery created a duplicate room")
	}
	// Changing a human-readable name keeps the Matrix room and updates metadata.
	obj.Spec.DisplayName, obj.Spec.Topic = "Engineering renamed", "Updated topic"
	obj.Spec.Members[0].Role = api.RoleModerator
	must(rooms.Update(ctx, obj))
	reconcile()
	run(t, identities, iq)
	var name event.RoomNameEventContent
	must(worker.StateEvent(ctx, roomID, event.StateRoomName, "", &name))
	if name.Name != "Engineering renamed" {
		t.Fatal("room name did not update")
	}
	var topic event.TopicEventContent
	must(worker.StateEvent(ctx, roomID, event.StateTopic, "", &topic))
	if topic.Topic != "Updated topic" {
		t.Fatal("room topic did not update")
	}
	_, e = worker.SendStateEvent(ctx, roomID, event.StateTopic, "", &event.TopicEventContent{Topic: "Moderator update"})
	must(e)
	obj = read()
	obj.Spec.Members[0].Role = api.RoleMember
	must(rooms.Update(ctx, obj))
	reconcile()
	run(t, identities, iq)
	if _, e = worker.SendStateEvent(ctx, roomID, event.StateTopic, "", &event.TopicEventContent{Topic: "Not allowed"}); e == nil {
		t.Fatal("member retained moderator rights")
	}
	// A missing reference is reported without adding a different account.
	obj = read()
	obj.Spec.Members = append(obj.Spec.Members, api.RoomMember{IdentityRef: "missing", Role: api.RoleMember})
	must(rooms.Update(ctx, obj))
	if _, e = rooms.Reconcile(ctx, rq); e == nil {
		t.Fatal("missing identity reference was not reported")
	}
	obj = read()
	if !meta.IsStatusConditionFalse(obj.Status.Conditions, "Ready") {
		t.Fatal("missing reference reported ready")
	}
	obj.Spec.Members = nil
	must(rooms.Update(ctx, obj))
	reconcile()
	run(t, identities, iq)
	membership(false)
	// Re-add, then delete the resource and wait for actual room removal.
	obj = read()
	obj.Spec.Members = []api.RoomMember{{IdentityRef: iq.Name, Role: api.RoleMember}}
	must(rooms.Update(ctx, obj))
	reconcile()
	run(t, identities, iq)
	membership(true)
	// Verify ownership protection before the correct room is deleted.
	if _, _, e = m.EnsureManagedRoom(ctx, "foreign-uid", "foreign-alias", string(roomID), "Wrong owner", "", "private", false); e == nil {
		t.Fatal("accepted foreign room ownership")
	}
	if _, e = m.VerifyRoomDeletion(ctx, "foreign-uid", "foreign-alias", string(roomID)); e == nil {
		t.Fatal("accepted deleting a foreign room")
	}
	must(rooms.Delete(ctx, read()))
	run(t, identities, iq)
	finishRoomDeletion(t, rooms, rq)
	membership(false)

}
