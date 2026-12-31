package controller

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"testing"
	"time"

	api "github.com/lthms/matrix-controller/api/v1alpha1"
	matrixapi "github.com/lthms/matrix-controller/internal/matrix"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
	ctrl "sigs.k8s.io/controller-runtime"
)

func testEmailMembers(t *testing.T, identities *Reconciler, base *matrixapi.Client) {
	t.Helper()
	ctx := context.Background()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	admin, e := mautrix.NewClient(base.URL, "", "")
	must(e)
	var nonce struct {
		Nonce string `json:"nonce"`
	}
	registration := admin.BuildURL(mautrix.SynapseAdminURLPath{"v1", "register"})
	_, e = admin.MakeRequest(ctx, "GET", registration, nil, &nonce)
	must(e)
	// Synapse's documented shared-secret registration, confined to this fixture.
	mac := hmac.New(sha1.New, []byte("disposable-test-registration-secret"))
	_, _ = mac.Write([]byte(nonce.Nonce + "\x00email-lookup\x00disposable-test-password\x00admin"))
	var login struct {
		Token string `json:"access_token"`
	}
	_, e = admin.MakeRequest(ctx, "POST", registration, map[string]any{"nonce": nonce.Nonce, "username": "email-lookup", "password": "disposable-test-password", "admin": true, "mac": hex.EncodeToString(mac.Sum(nil))}, &login)
	must(e)
	admin.AccessToken = login.Token
	base.AdminToken = login.Token
	// Only the email resolver receives the admin token; all room actions use AS.
	m := *base
	m.AdminToken = login.Token
	m.HumanAuthProvider = "oidc-keycloak"
	createHuman := func(name, email string) *mautrix.Client {
		t.Helper()
		user := "@" + name + ":identity.test"
		_, e := admin.MakeRequest(ctx, "PUT", admin.BuildURL(mautrix.SynapseAdminURLPath{"v2", "users", user}), map[string]any{"password": "disposable-human-password", "threepids": []map[string]string{{"medium": "email", "address": email}}, "external_ids": []map[string]string{{"auth_provider": "oidc-keycloak", "external_id": name}}}, nil)
		must(e)
		var token struct {
			Token string `json:"access_token"`
		}
		_, e = admin.MakeRequest(ctx, "POST", admin.BuildURL(mautrix.SynapseAdminURLPath{"v1", "users", user, "login"}), map[string]any{}, &token)
		must(e)
		human, e := mautrix.NewClient(base.URL, id.UserID(user), token.Token)
		must(e)
		return human
	}
	alice := createHuman("alice", "alice@example.test")
	bob := createHuman("bob", "bob@example.test")
	rooms := &RoomReconciler{Client: identities.Client, Matrix: &m}
	room := &api.MatrixRoom{ObjectMeta: metav1.ObjectMeta{Name: "email-members", Namespace: "test"}, Spec: api.MatrixRoomSpec{DisplayName: "Email members", Members: []api.RoomMember{{Email: "ALICE@example.test", Role: api.RoleModerator}}}}
	must(rooms.Create(ctx, room))
	q := ctrl.Request{NamespacedName: types.NamespacedName{Name: room.Name, Namespace: room.Namespace}}
	read := func() *api.MatrixRoom {
		t.Helper()
		o := new(api.MatrixRoom)
		must(rooms.Get(ctx, q.NamespacedName, o))
		return o
	}
	runRoom := func() { t.Helper(); _, err := rooms.Reconcile(ctx, q); must(err) }
	runRoom()
	runRoom()
	roomID := id.RoomID(read().Status.RoomID)
	owner, e := mautrix.NewClient(base.URL, id.UserID(base.Sender), base.Token)
	must(e)
	owner.SetAppServiceUserID = true
	var member event.MemberEventContent
	must(owner.StateEvent(ctx, roomID, event.StateMember, string(alice.UserID), &member))
	if member.Membership != event.MembershipInvite {
		t.Fatal("human was not invited, or was auto-joined")
	}
	_, e = alice.JoinRoomByID(ctx, roomID)
	must(e)
	_, e = alice.SendStateEvent(ctx, roomID, event.StateTopic, "", &event.TopicEventContent{Topic: "Moderator"})
	must(e)
	// A person invited outside the declaration is never reconciled away.
	_, e = owner.InviteUser(ctx, roomID, &mautrix.ReqInviteUser{UserID: bob.UserID})
	must(e)
	_, e = bob.JoinRoomByID(ctx, roomID)
	must(e)
	room = read()
	room.Spec.Members[0].Role = api.RoleMember
	must(rooms.Update(ctx, room))
	runRoom()
	if _, e = alice.SendStateEvent(ctx, roomID, event.StateTopic, "", &event.TopicEventContent{Topic: "Denied"}); e == nil {
		t.Fatal("human role was not lowered")
	}
	// Closing freezes both declared and manually invited members, preserving history.
	room = read()
	room.Spec.Closed = true
	must(rooms.Update(ctx, room))
	runRoom()
	var name event.RoomNameEventContent
	must(owner.StateEvent(ctx, roomID, event.StateRoomName, "", &name))
	if name.Name != "Email members (closed)" {
		t.Fatal("closed room name not updated")
	}
	for _, user := range []*mautrix.Client{alice, bob} {
		if _, e = user.SendText(ctx, roomID, "Must not be sent"); e == nil {
			t.Fatal("closed room accepted a message")
		}
	}
	must(bob.StateEvent(ctx, roomID, event.StateTopic, "", &event.TopicEventContent{}))
	room = read()
	room.Spec.Members[0].Role = api.RoleModerator
	must(rooms.Update(ctx, room))
	runRoom()
	if _, e = alice.SendText(ctx, roomID, "Still closed"); e == nil {
		t.Fatal("role update reopened a closed room")
	}
	runRoom() // Closing is stable across repeated reconciliation.
	room = read()
	room.Spec.Closed = false
	must(rooms.Update(ctx, room))
	runRoom()
	if _, e = bob.SendText(ctx, roomID, "Open again"); e != nil {
		t.Fatal("reopened room still read-only")
	}
	if _, e = alice.SendStateEvent(ctx, roomID, event.StateTopic, "", &event.TopicEventContent{Topic: "Restored moderator"}); e != nil {
		t.Fatal("reopen lost the role changed while closed")
	}
	// Schema rejects invalid selectors and duplicate email addresses.
	for _, members := range [][]api.RoomMember{
		{{Email: "alice@example.test", IdentityRef: "agent", Role: api.RoleMember}},
		{{Role: api.RoleMember}},
		{{Email: "alice@example.test", Role: api.RoleMember}, {Email: "ALICE@example.test", Role: api.RoleMember}},
		{{Email: "not-an-email", Role: api.RoleMember}},
	} {
		invalid := read()
		invalid.Spec.Members = members
		if e := rooms.Update(ctx, invalid); e == nil {
			t.Fatal("schema allowed invalid email member declaration")
		}
	}
	room = read()
	room.Spec.Members = nil
	must(rooms.Update(ctx, room))
	runRoom()
	must(owner.StateEvent(ctx, roomID, event.StateMember, string(alice.UserID), &member))
	if member.Membership != event.MembershipLeave {
		t.Fatal("removed email member retained access")
	}
	must(owner.StateEvent(ctx, roomID, event.StateMember, string(bob.UserID), &member))
	if member.Membership != event.MembershipJoin {
		t.Fatal("unlisted human member was removed")
	}
	room = read()
	room.Spec.Members = []api.RoomMember{{Email: "alice@example.test", Role: api.RoleMember}}
	must(rooms.Update(ctx, room))
	runRoom()
	// Deletion requires the separate admin credential and purges all members.
	m.AdminToken = ""
	must(rooms.Delete(ctx, read()))
	if _, err := rooms.Reconcile(ctx, q); err == nil {
		t.Fatal("deletion succeeded without admin credential")
	}
	m.AdminToken = login.Token
	finishRoomDeletion(t, rooms, q)
	var ignored any
	_, e = admin.MakeRequest(ctx, "GET", admin.BuildURL(mautrix.SynapseAdminURLPath{"v1", "rooms", string(roomID)}), nil, &ignored)
	if !errors.Is(e, mautrix.MNotFound) {
		t.Fatal("deleted room still exists on Synapse")
	}
}

func finishRoomDeletion(t *testing.T, rooms *RoomReconciler, q ctrl.Request) {
	t.Helper()
	ctx := context.Background()
	for range 100 {
		if _, err := rooms.Reconcile(ctx, q); err != nil {
			t.Fatal(err)
		}
		err := rooms.Get(ctx, q.NamespacedName, new(api.MatrixRoom))
		if apierrors.IsNotFound(err) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("room deletion did not finish")
}
