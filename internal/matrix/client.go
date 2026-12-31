// Package matrix uses the standard application-service and client-server APIs.
package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

type Client struct{ URL, ServerName, Token, Sender, AdminToken, HumanAuthProvider string }

func (m *Client) client(user, token string, as bool) (*mautrix.Client, error) {
	c, err := mautrix.NewClient(m.URL, id.UserID(user), token)
	if err != nil {
		return nil, errors.New("invalid Matrix service URL")
	}
	c.SetAppServiceUserID = as
	c.Client = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	c.Log = zerolog.Nop() // Never log request bodies, tokens, or authorization headers.
	return c, nil
}
func (m *Client) as(user string) (*mautrix.Client, error) { return m.client(user, m.Token, true) }
func safe(op string, err error) error {
	if err == nil {
		return nil
	}
	var h mautrix.HTTPError
	if errors.As(err, &h) && h.Response != nil {
		return fmt.Errorf("%s: Matrix HTTP %d", op, h.Response.StatusCode)
	}
	return fmt.Errorf("%s: Matrix request failed", op)
}
func (m *Client) register(ctx context.Context, user string) error {
	c, e := m.client("", m.Token, false)
	if e != nil {
		return e
	}
	_, e = c.GetProfile(ctx, id.UserID(user))
	if e == nil {
		return nil
	}
	var missing mautrix.HTTPError
	if !errors.As(e, &missing) || !missing.IsStatus(http.StatusNotFound) {
		return safe("check account profile", e)
	}
	localpart, _, e := id.UserID(user).Parse()
	if e != nil {
		return errors.New("invalid Matrix user ID")
	}
	_, _, e = c.Register(ctx, &mautrix.ReqRegister[any]{Username: localpart, Type: mautrix.AuthType("m.login.application_service"), InhibitLogin: true})
	if errors.Is(e, mautrix.MUserInUse) {
		return nil
	}
	return safe("register account", e)
}
func (m *Client) EnsureAccount(ctx context.Context, user, displayName string) error {
	if !strings.HasPrefix(user, "@workload_") || !strings.HasSuffix(user, ":"+m.ServerName) {
		return errors.New("user outside workload namespace")
	}
	if e := m.register(ctx, m.Sender); e != nil {
		return e
	}
	if e := m.register(ctx, user); e != nil {
		return e
	}
	c, e := m.as(user)
	if e != nil {
		return e
	}
	current, e := c.GetDisplayName(ctx, id.UserID(user))
	if e != nil {
		return safe("read display name", e)
	}
	if current.DisplayName == displayName {
		return nil
	}
	return safe("set display name", c.SetDisplayName(ctx, displayName))
}
func (m *Client) TokenValid(ctx context.Context, user, token string) (bool, error) {
	c, e := m.client(user, token, false)
	if e != nil {
		return false, e
	}
	who, e := c.Whoami(ctx)
	if errors.Is(e, mautrix.MUnknownToken) || errors.Is(e, mautrix.MMissingToken) {
		return false, nil
	}
	if e != nil {
		return false, safe("check workload session", e)
	}
	return string(who.UserID) == user, nil
}
func (m *Client) Revoke(ctx context.Context, user string) error {
	c, e := m.as(user)
	if e != nil {
		return e
	}
	_, e = c.LogoutAll(ctx)
	return safe("revoke workload sessions", e)
}
func (m *Client) Issue(ctx context.Context, user string) (string, error) {
	c, e := m.client("", m.Token, false)
	if e != nil {
		return "", e
	}
	r, e := c.Login(ctx, &mautrix.ReqLogin{Type: mautrix.AuthType("m.login.application_service"), Identifier: mautrix.UserIdentifier{Type: mautrix.IdentifierTypeUser, User: user}, DeviceID: "kubernetes", InitialDeviceDisplayName: "Kubernetes workload"})
	if e != nil {
		return "", safe("issue workload session", e)
	}
	return r.AccessToken, nil
}
func (m *Client) manager(ctx context.Context, room string) (*mautrix.Client, error) {
	c, e := m.as(m.Sender)
	if e != nil {
		return nil, e
	}
	_, e = c.JoinRoomByID(ctx, id.RoomID(room))
	if e != nil {
		return nil, safe("join as room manager (invite it first)", e)
	}
	return c, nil
}
func (m *Client) power(ctx context.Context, c *mautrix.Client, room, user string, level *int) error {
	closed, err := m.closedState(ctx, c, id.RoomID(room))
	if err != nil {
		return err
	}
	if closed.Closed {
		if closed.Original == nil {
			return errors.New("closed room has no saved permissions")
		}
		users, _ := closed.Original["users"].(map[string]any)
		if users == nil {
			users = map[string]any{}
		}
		old, exists := users[user]
		changed := false
		if level == nil {
			if exists {
				delete(users, user)
				changed = true
			}
		} else if old != float64(*level) {
			users[user] = float64(*level)
			changed = true
		}
		if changed {
			closed.Original["users"] = users
			if _, err = c.SendStateEvent(ctx, id.RoomID(room), closedEvent, "", closed); err != nil {
				return safe("update saved room role", err)
			}
		}
		if level != nil {
			zero := 0
			level = &zero
		}
	}
	// Preserve all unrelated fields, including extension fields.
	var content map[string]any
	e := c.StateEvent(ctx, id.RoomID(room), event.StatePowerLevels, "", &content)
	if e != nil {
		return safe("read room power levels", e)
	}
	if level != nil {
		raw, _ := json.Marshal(content)
		var levels event.PowerLevelsEventContent
		if e = json.Unmarshal(raw, &levels); e != nil {
			return errors.New("invalid room power levels")
		}
		levels.CreateEvent, e = c.FullStateEvent(ctx, id.RoomID(room), event.StateCreate, "")
		if e != nil {
			return safe("read room creator", e)
		}
		if *level >= levels.GetUserLevel(id.UserID(m.Sender)) {
			return errors.New("workload power level must be below the room manager's level")
		}
	}
	users, _ := content["users"].(map[string]any)
	if users == nil {
		users = map[string]any{}
	}
	if level == nil {
		if _, ok := users[user]; !ok {
			return nil
		}
		delete(users, user)
	} else {
		if old, ok := users[user].(float64); ok && old == float64(*level) {
			return nil
		}
		users[user] = *level
	}
	content["users"] = users
	_, e = c.SendStateEvent(ctx, id.RoomID(room), event.StatePowerLevels, "", content)
	return safe("set room power level (check room manager permissions)", e)
}
func (m *Client) SetRoom(ctx context.Context, user, room string, level int) error {
	manager, e := m.manager(ctx, room)
	if e != nil {
		return e
	}
	if e = m.power(ctx, manager, room, user, &level); e != nil {
		return e
	}
	worker, e := m.as(user)
	if e != nil {
		return e
	}
	joined, e := worker.JoinedRooms(ctx)
	if e != nil {
		return safe("read memberships", e)
	}
	found := false
	for _, r := range joined.JoinedRooms {
		if string(r) == room {
			found = true
		}
	}
	if !found {
		_, e = manager.InviteUser(ctx, id.RoomID(room), &mautrix.ReqInviteUser{UserID: id.UserID(user)})
		if e != nil {
			return safe("invite workload", e)
		}
		_, e = worker.JoinRoomByID(ctx, id.RoomID(room))
		if e != nil {
			return safe("join workload room", e)
		}
	}
	return nil
}
func (m *Client) RemoveRoom(ctx context.Context, user, room string) error {
	manager, e := m.manager(ctx, room)
	if e != nil {
		if m.AdminToken != "" {
			exists, err := m.roomExists(ctx, room)
			if err == nil && !exists {
				return nil
			}
		}
		return e
	}
	worker, e := m.as(user)
	if e != nil {
		return e
	}
	var member event.MemberEventContent
	e = manager.StateEvent(ctx, id.RoomID(room), event.StateMember, user, &member)
	if e != nil && !errors.Is(e, mautrix.MNotFound) {
		return safe("read workload membership", e)
	}
	// Leave before removing the override: the room default may grant more rights.
	if member.Membership == event.MembershipJoin || member.Membership == event.MembershipInvite {
		if _, e = worker.LeaveRoom(ctx, id.RoomID(room)); e != nil {
			return safe("leave managed room", e)
		}
	}
	return m.power(ctx, manager, room, user, nil)
}
