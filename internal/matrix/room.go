package matrix

import (
	"context"
	"errors"
	"reflect"
	"strings"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const roomOwnerKey = "coffee.soap.platform.matrix.room_uid"

// EnsureManagedRoom recovers a successful create whose response/status write
// was lost through its deterministic alias. Never adopt another room.
func (m *Client) EnsureManagedRoom(ctx context.Context, uid, localpart, storedID, name, topic, visibility string, closed bool) (string, string, error) {
	if visibility == "" {
		visibility = "private"
	}
	if visibility != "private" && visibility != "public" {
		return "", "", errors.New("unsupported room visibility")
	}
	joinRule := "invite"
	directoryVisibility := mautrix.RoomDirectoryVisibilityPrivate
	if visibility == "public" {
		joinRule = "public"
		directoryVisibility = mautrix.RoomDirectoryVisibilityPublic
	}
	if uid == "" {
		return "", "", errors.New("room has no Kubernetes UID")
	}
	if err := m.register(ctx, m.Sender); err != nil {
		return "", "", err
	}
	c, err := m.as(m.Sender)
	if err != nil {
		return "", "", err
	}
	alias := id.RoomAlias("#" + localpart + ":" + m.ServerName)
	roomID := id.RoomID(storedID)
	resolved, err := c.ResolveAlias(ctx, alias)
	aliasMissing := errors.Is(err, mautrix.MNotFound)
	if err == nil {
		if roomID != "" && roomID != resolved.RoomID {
			return "", "", errors.New("managed room alias points to another room")
		}
		roomID = resolved.RoomID
	} else if !errors.Is(err, mautrix.MNotFound) {
		return "", "", safe("resolve managed room alias", err)
	} else if roomID == "" {
		stateKey := ""
		created, createErr := c.CreateRoom(ctx, &mautrix.ReqCreateRoom{
			Visibility: "private", Preset: "private_chat", RoomAliasName: localpart,
			Name: name, Topic: topic,
			CreationContent: map[string]any{"m.federate": false, roomOwnerKey: uid},
			InitialState:    []*event.Event{{Type: event.StateHistoryVisibility, StateKey: &stateKey, Content: event.Content{Raw: map[string]any{"history_visibility": "joined"}}}},
		})
		if createErr != nil {
			return "", "", safe("create managed room (retry resolves its alias)", createErr)
		}
		roomID = created.RoomID
		aliasMissing = false
	}
	create, err := c.FullStateEvent(ctx, roomID, event.StateCreate, "")
	if err != nil {
		return "", "", safe("verify managed room owner", err)
	}
	if create.Sender != id.UserID(m.Sender) || create.Content.Raw[roomOwnerKey] != uid || create.Content.Raw["m.federate"] != false {
		return "", "", errors.New("room does not belong to this MatrixRoom resource")
	}
	// Restore a missing alias only after proving the recorded room's ownership.
	if aliasMissing {
		if _, err = c.CreateAlias(ctx, alias, roomID); err != nil {
			return "", "", safe("restore managed room alias", err)
		}
		check, e := c.ResolveAlias(ctx, alias)
		if e != nil {
			return "", "", safe("verify managed room alias", e)
		}
		if check.RoomID != roomID {
			return "", "", errors.New("managed room alias points to another room")
		}
	}
	var encryption map[string]any
	err = c.StateEvent(ctx, roomID, event.StateEncryption, "", &encryption)
	if err == nil {
		return "", "", errors.New("managed room has encryption enabled; encrypted rooms are unsupported")
	}
	if !errors.Is(err, mautrix.MNotFound) {
		return "", "", safe("check room encryption", err)
	}
	if err = m.setClosed(ctx, c, roomID, closed); err != nil {
		return "", "", err
	}
	if closed && !strings.HasSuffix(name, " (closed)") {
		name += " (closed)"
	}
	for _, state := range []struct {
		kind    event.Type
		content map[string]any
	}{
		{event.StateRoomName, map[string]any{"name": name}},
		{event.StateTopic, map[string]any{"topic": topic}},
		{event.StateJoinRules, map[string]any{"join_rule": joinRule}},
		{event.StateHistoryVisibility, map[string]any{"history_visibility": "joined"}},
		{event.StateGuestAccess, map[string]any{"guest_access": "forbidden"}},
	} {
		var current map[string]any
		err = c.StateEvent(ctx, roomID, state.kind, "", &current)
		if err != nil && !errors.Is(err, mautrix.MNotFound) {
			return "", "", safe("read managed room settings", err)
		}
		if !reflect.DeepEqual(current, state.content) {
			if _, err = c.SendStateEvent(ctx, roomID, state.kind, "", state.content); err != nil {
				return "", "", safe("update managed room settings", err)
			}
		}
	}
	currentVisibility, err := c.GetRoomDirectoryVisibility(ctx, roomID)
	if err != nil {
		return "", "", safe("read room directory visibility", err)
	}
	if currentVisibility != directoryVisibility {
		if err = c.PublishRoomToDirectory(ctx, roomID, directoryVisibility); err != nil {
			return "", "", safe("update room directory visibility", err)
		}
	}
	return string(roomID), string(alias), nil
}
