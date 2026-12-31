package matrix

import (
	"context"
	"errors"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func (m *Client) admin() (*mautrix.Client, error) {
	if m.AdminToken == "" {
		return nil, errors.New("room deletion requires the separate Synapse admin token")
	}
	return m.client("", m.AdminToken, false)
}
func (m *Client) roomExists(ctx context.Context, room string) (bool, error) {
	c, err := m.admin()
	if err != nil {
		return false, err
	}
	_, err = c.MakeRequest(ctx, "GET", c.BuildURL(mautrix.SynapseAdminURLPath{"v1", "rooms", room}), nil, nil)
	if errors.Is(err, mautrix.MNotFound) {
		return false, nil
	}
	if err != nil {
		return false, safe("check room existence", err)
	}
	return true, nil
}

// The caller must persist this verified ID before starting destructive actions.
func (m *Client) VerifyRoomDeletion(ctx context.Context, uid, localpart, storedID string) (string, error) {
	if uid == "" {
		return "", errors.New("room has no Kubernetes UID")
	}
	c, err := m.as(m.Sender)
	if err != nil {
		return "", err
	}
	roomID := id.RoomID(storedID)
	if roomID == "" {
		alias, e := c.ResolveAlias(ctx, id.RoomAlias("#"+localpart+":"+m.ServerName))
		if errors.Is(e, mautrix.MNotFound) {
			return "", nil
		}
		if e != nil {
			return "", safe("recover room for deletion", e)
		}
		roomID = alias.RoomID
	}
	exists, err := m.roomExists(ctx, string(roomID))
	if err != nil {
		return "", err
	}
	if !exists {
		return "", nil
	}
	create, err := c.FullStateEvent(ctx, roomID, event.StateCreate, "")
	if err != nil {
		return "", safe("verify room before deletion", err)
	}
	if create.Sender != id.UserID(m.Sender) || create.Content.Raw[roomOwnerKey] != uid || create.Content.Raw["m.federate"] != false {
		return "", errors.New("refusing to delete a room owned by another resource")
	}
	return string(roomID), nil
}

// DeleteRoom only receives the durably verified ID from the deletion journal.
// Status is read by room ID so a lost DELETE response can be recovered.
func (m *Client) DeleteRoom(ctx context.Context, room string) (bool, error) {
	c, err := m.admin()
	if err != nil {
		return false, err
	}
	exists, err := m.roomExists(ctx, room)
	if err != nil || !exists {
		return !exists && err == nil, err
	}
	var jobs struct {
		Results []struct {
			Status string `json:"status"`
		} `json:"results"`
	}
	_, err = c.MakeRequest(ctx, "GET", c.BuildURL(mautrix.SynapseAdminURLPath{"v2", "rooms", room, "delete_status"}), nil, &jobs)
	if err != nil && !errors.Is(err, mautrix.MNotFound) {
		return false, safe("check room deletion status", err)
	}
	for _, job := range jobs.Results {
		if job.Status == "active" || job.Status == "scheduled" {
			return false, nil
		}
	}
	// A failed job can retry. Successful deletion is confirmed by room absence.
	_, err = c.MakeRequest(ctx, "DELETE", c.BuildURL(mautrix.SynapseAdminURLPath{"v2", "rooms", room}), map[string]any{"block": true, "purge": true}, nil)
	return false, safe("delete owned Matrix room", err)
}
