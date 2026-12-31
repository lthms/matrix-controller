package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

var closedEvent = event.Type{Type: "coffee.soap.platform.matrix.closed", Class: event.StateEventType}

type roomClosedState struct {
	Closed   bool           `json:"closed"`
	Original map[string]any `json:"original_power_levels,omitempty"`
}

func (m *Client) closedState(ctx context.Context, c *mautrix.Client, room id.RoomID) (roomClosedState, error) {
	var state roomClosedState
	evt, err := c.FullStateEvent(ctx, room, closedEvent, "")
	if errors.Is(err, mautrix.MNotFound) {
		return state, nil
	}
	if err != nil {
		return state, safe("read room closed state", err)
	}
	if evt.Sender != id.UserID(m.Sender) {
		return state, errors.New("room closed state was written by another account")
	}
	raw, err := json.Marshal(evt.Content.Raw)
	if err != nil {
		return state, errors.New("invalid room closed state")
	}
	if err = json.Unmarshal(raw, &state); err != nil {
		return state, errors.New("invalid room closed state")
	}
	return state, nil
}
func (m *Client) setClosed(ctx context.Context, c *mautrix.Client, room id.RoomID, want bool) error {
	state, err := m.closedState(ctx, c, room)
	if err != nil {
		return err
	}
	var levels map[string]any
	if err = c.StateEvent(ctx, room, event.StatePowerLevels, "", &levels); err != nil {
		return safe("read room permissions", err)
	}
	// Only the room manager may write the recovery snapshot.
	events, _ := levels["events"].(map[string]any)
	if events == nil {
		events = map[string]any{}
	}
	if events[closedEvent.Type] != float64(100) {
		events[closedEvent.Type] = float64(100)
		levels["events"] = events
		if _, err = c.SendStateEvent(ctx, room, event.StatePowerLevels, "", levels); err != nil {
			return safe("protect room closed state", err)
		}
	}
	if !want {
		if !state.Closed {
			return nil
		}
		if state.Original == nil {
			return errors.New("closed room has no saved permissions")
		}
		// Restore before clearing the snapshot, so an interrupted reopen can retry.
		if _, err = c.SendStateEvent(ctx, room, event.StatePowerLevels, "", state.Original); err != nil {
			return safe("restore open room permissions", err)
		}
		_, err = c.SendStateEvent(ctx, room, closedEvent, "", &roomClosedState{})
		return safe("mark room open", err)
	}
	if !state.Closed {
		state = roomClosedState{Closed: true, Original: levels}
		if _, err = c.SendStateEvent(ctx, room, closedEvent, "", state); err != nil {
			return safe("save permissions before closing", err)
		}
	}
	// Copy the current event without changing unrelated extension fields.
	raw, _ := json.Marshal(levels)
	var frozen map[string]any
	if err = json.Unmarshal(raw, &frozen); err != nil {
		return errors.New("invalid room permissions")
	}
	users, _ := frozen["users"].(map[string]any)
	if users == nil {
		users = map[string]any{}
	}
	for user := range users {
		// Room v12 creators have implicit authority and must not be added here.
		if user != m.Sender {
			users[user] = float64(0)
		}
	}
	frozen["users"] = users
	frozen["users_default"] = float64(0)
	for _, key := range []string{"events_default", "state_default", "invite", "kick", "ban", "redact"} {
		frozen[key] = float64(100)
	}
	frozenEvents, _ := frozen["events"].(map[string]any)
	for kind := range frozenEvents {
		frozenEvents[kind] = float64(100)
	}
	frozen["notifications"] = map[string]any{"room": float64(100)}
	if reflect.DeepEqual(levels, frozen) {
		return nil
	}
	_, err = c.SendStateEvent(ctx, room, event.StatePowerLevels, "", frozen)
	return safe("make room read-only", err)
}
