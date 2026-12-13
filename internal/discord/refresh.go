package discord

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"

	"atrophy/navirpc/internal/auth"
)

var _ auth.Refresher = Refresher{}

type Refresher struct {
	D Doer
}

func (r Refresher) Refresh(clientID, refreshToken string) (access, newRefresh string, expiresIn int64, err error) {
	form := url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {refreshToken}}
	resp, err := r.D.Do(Request{
		Method:    "POST",
		URL:       apiBase + "/oauth2/token",
		Headers:   map[string]string{"Content-Type": "application/x-www-form-urlencoded", "User-Agent": UserAgent},
		Body:      []byte(form.Encode()),
		TimeoutMs: 10000,
	})
	if err != nil {
		return "", "", 0, errors.New("token refresh transport failed")
	}
	if resp.StatusCode == 429 {
		var body struct {
			Retry json.RawMessage `json:"retry_after"`
		}
		if json.Unmarshal(resp.Body, &body) != nil {
			body.Retry = nil
		}
		return "", "", 0, &auth.RenewalRefusal{WaitMs: retryAfterMs(resp.Headers, body.Retry)}
	}
	if resp.StatusCode == 400 {
		var fields map[string]json.RawMessage
		var reason string
		if json.Unmarshal(resp.Body, &fields) == nil &&
			json.Unmarshal(fields["error"], &reason) == nil && reason == "invalid_grant" {
			return "", "", 0, auth.ErrInvalidGrant
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", 0, fmt.Errorf("token refresh http %d", resp.StatusCode)
	}
	return decodeGrant(resp.Body)
}

func decodeGrant(body []byte) (access, rotated string, lifetime int64, err error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return "", "", 0, errors.New("invalid refresh reply")
	}
	if raw, ok := fields["refresh_token"]; ok {
		if json.Unmarshal(raw, &rotated) != nil || rotated == "" {
			return "", "", 0, errors.New("invalid refresh token in reply")
		}
	}
	if json.Unmarshal(fields["access_token"], &access) != nil || !auth.HasBearer(access) ||
		json.Unmarshal(fields["expires_in"], &lifetime) != nil || lifetime <= 0 {
		return "", rotated, 0, errors.New("invalid bearer in refresh reply")
	}
	return access, rotated, lifetime, nil
}
