package matrix

import (
	"context"
	"errors"
	"strings"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// Human membership uses the room manager's authority, never impersonation.
func (m *Client) validateHuman(user string) error {
	localpart, server, err := id.UserID(user).Parse()
	if err != nil || localpart == "" || server != m.ServerName || user == m.Sender || strings.HasPrefix(localpart, "workload_") {
		return errors.New("email member must resolve to a local human account")
	}
	return nil
}

func (m *Client) InviteHuman(ctx context.Context, user, room string, level int) error {
	if err := m.validateHuman(user); err != nil {
		return err
	}
	manager, err := m.manager(ctx, room)
	if err != nil {
		return err
	}
	var member event.MemberEventContent
	err = manager.StateEvent(ctx, id.RoomID(room), event.StateMember, user, &member)
	if err != nil && !errors.Is(err, mautrix.MNotFound) {
		return safe("read human membership", err)
	}
	if member.Membership == event.MembershipBan {
		return errors.New("email member is banned from the room")
	}
	if err = m.power(ctx, manager, room, user, &level); err != nil {
		return err
	}
	if member.Membership == event.MembershipJoin || member.Membership == event.MembershipInvite {
		return nil
	}
	_, err = manager.InviteUser(ctx, id.RoomID(room), &mautrix.ReqInviteUser{UserID: id.UserID(user)})
	return safe("invite human member", err)
}

func (m *Client) RemoveHuman(ctx context.Context, user, room string) error {
	if err := m.validateHuman(user); err != nil {
		return err
	}
	manager, err := m.manager(ctx, room)
	if err != nil {
		return err
	}
	var member event.MemberEventContent
	err = manager.StateEvent(ctx, id.RoomID(room), event.StateMember, user, &member)
	if err != nil && !errors.Is(err, mautrix.MNotFound) {
		return safe("read human membership", err)
	}
	// Remove membership before its role: room defaults may grant higher rights.
	if member.Membership == event.MembershipJoin || member.Membership == event.MembershipInvite {
		if _, err = manager.KickUser(ctx, id.RoomID(room), &mautrix.ReqKickUser{UserID: id.UserID(user), Reason: "Managed room membership removed"}); err != nil {
			return safe("remove human membership", err)
		}
	}
	return m.power(ctx, manager, room, user, nil)
}
