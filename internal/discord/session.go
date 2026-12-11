package discord

import (
	"encoding/json"
	"strconv"
	"strings"

	"atrophy/navirpc/internal/presence"
)

var _ presence.Publisher = Publisher{}

type Publisher struct {
	D Doer
}

func (p Publisher) Publish(_ string, d presence.Desired, sessionToken string, c presence.Creds) (string, error) {
	op := "create"
	payload := map[string]any{"activities": []wireActivity{toWire(d.Act, c.ClientID)}}
	if sessionToken != "" {
		op = "update"
		payload["token"] = sessionToken
	}
	resp, err := p.post(op, "/users/@me/headless-sessions", c.Access, payload)
	if err != nil {
		return "", err
	}
	var out struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(resp.Body, &out) == nil && strings.TrimSpace(out.Token) != "" {
		return out.Token, nil
	}
	if sessionToken != "" {
		return sessionToken, nil
	}
	return "", &presence.SessionError{Op: op, Kind: presence.Uncertain, Status: resp.StatusCode}
}

func (p Publisher) Clear(_, sessionToken string, c presence.Creds) error {
	if sessionToken == "" {
		return nil
	}
	_, err := p.post("delete", "/users/@me/headless-sessions/delete", c.Access, map[string]string{"token": sessionToken})
	return err
}

func (p Publisher) post(op, path, bearer string, payload any) (Response, error) {
	if bearer == "" {
		return Response{}, &presence.SessionError{Op: op, Kind: presence.NotSent}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Response{}, &presence.SessionError{Op: op, Kind: presence.NotSent}
	}
	resp, err := p.D.Do(Request{
		Method:    "POST",
		URL:       apiBase + path,
		Headers:   map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + bearer, "User-Agent": UserAgent},
		Body:      body,
		TimeoutMs: 10000,
	})
	if err != nil {
		return Response{}, &presence.SessionError{Op: op, Kind: presence.Uncertain}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Response{}, sessionFailure(op, resp)
	}
	return resp, nil
}

func sessionFailure(op string, resp Response) *presence.SessionError {
	e := &presence.SessionError{Op: op, Kind: presence.Unclassified, Status: resp.StatusCode}
	var fields map[string]json.RawMessage
	if json.Unmarshal(resp.Body, &fields) != nil {
		fields = nil
	} else {
		var code int
		if json.Unmarshal(fields["code"], &code) == nil {
			e.Code = code
		}
	}
	switch {
	case e.Status == 429:
		e.Kind, e.WaitMs = presence.Throttled, retryAfterMs(resp.Headers)
	case e.Status == 401:
		e.Kind = presence.BearerRejected
	case e.Status >= 500 && e.Status < 600:
		e.Kind = presence.Uncertain
	case e.Status == 400 && op != "delete":
		var invalid map[string]any
		if json.Unmarshal(fields["errors"], &invalid) == nil {
			if activity, ok := invalid["activities"].(map[string]any); ok && hasFieldError(activity) {
				e.Kind = presence.CardRejected
			}
		}
	}
	return e
}

func hasFieldError(fields map[string]any) bool {
	if issues, ok := fields["_errors"].([]any); ok {
		for _, issue := range issues {
			if detail, ok := issue.(map[string]any); ok {
				if code, ok := detail["code"].(string); ok && code != "" {
					return true
				}
			}
		}
	}
	for key, field := range fields {
		if key != "_errors" {
			if child, ok := field.(map[string]any); ok && hasFieldError(child) {
				return true
			}
		}
	}
	return false
}

func retryAfterMs(h map[string]string) int64 {
	for _, k := range []string{"Retry-After", "X-RateLimit-Reset-After"} {
		if v := headerGet(h, k); v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
				return int64(f * 1000)
			}
		}
	}
	return 2000
}

func headerGet(h map[string]string, key string) string {
	for k, v := range h {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}
