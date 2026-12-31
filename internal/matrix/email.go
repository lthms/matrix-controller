package matrix

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"maunium.net/go/mautrix"
)

// ResolveEmail uses the separate admin credential only for read-only lookup.
// That usage does not restrict the underlying token's server-admin privileges.
func (m *Client) ResolveEmail(ctx context.Context, address string) (string, error) {
	if m.AdminToken == "" {
		return "", errors.New("email lookup requires the separate Synapse admin token")
	}
	if m.HumanAuthProvider == "" {
		return "", errors.New("email lookup requires a human authentication provider")
	}
	address = strings.ToLower(address)
	c, err := m.client("", m.AdminToken, false)
	if err != nil {
		return "", err
	}
	var result struct {
		UserID string `json:"user_id"`
	}
	_, err = c.MakeRequest(ctx, http.MethodGet, c.BuildURL(mautrix.BaseURLPath{"_synapse", "admin", "v1", "threepid", "email", "users", address}), nil, &result)
	if errors.Is(err, mautrix.MNotFound) {
		return "", errors.New("email has no Matrix account; sign in with Platform login first")
	}
	if err != nil {
		return "", safe("resolve human email", err)
	}
	if err = m.validateHuman(result.UserID); err != nil {
		return "", err
	}
	var account struct {
		Name         string  `json:"name"`
		Deactivated  bool    `json:"deactivated"`
		Locked       bool    `json:"locked"`
		Suspended    bool    `json:"suspended"`
		Guest        bool    `json:"is_guest"`
		AppServiceID *string `json:"appservice_id"`
		ExternalIDs  []struct {
			Provider string `json:"auth_provider"`
			ID       string `json:"external_id"`
		} `json:"external_ids"`
		ThreePIDs []struct {
			Medium  string `json:"medium"`
			Address string `json:"address"`
		} `json:"threepids"`
	}
	_, err = c.MakeRequest(ctx, http.MethodGet, c.BuildURL(mautrix.BaseURLPath{"_synapse", "admin", "v2", "users", result.UserID}), nil, &account)
	if err != nil {
		return "", safe("check human account", err)
	}
	if account.Name != result.UserID || account.Deactivated || account.Locked || account.Suspended || account.Guest || account.AppServiceID != nil {
		return "", errors.New("email resolved to an unavailable or non-human account")
	}
	human, matches := false, false
	for _, link := range account.ExternalIDs {
		if link.Provider == m.HumanAuthProvider && link.ID != "" {
			human = true
		}
	}
	for _, threepid := range account.ThreePIDs {
		if threepid.Medium == "email" && strings.ToLower(threepid.Address) == address {
			matches = true
		}
	}
	if !human || !matches {
		return "", errors.New("email is not associated with the configured human login provider")
	}
	return result.UserID, nil
}
