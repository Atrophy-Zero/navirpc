package discord

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"

	"atrophy/navirpc/internal/auth"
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
	if !auth.HasBearer(bearer) {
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
		e.Kind, e.WaitMs = presence.Throttled, retryAfterMs(resp.Headers, fields["retry_after"])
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

func retryAfterMs(headers map[string]string, body json.RawMessage) int64 {
	wait := secondsToMs(string(body))
	for k, v := range headers {
		if strings.EqualFold(k, "Retry-After") || strings.EqualFold(k, "X-RateLimit-Reset-After") {
			wait = max(wait, secondsToMs(v))
		}
	}
	if wait == 0 {
		return 2000
	}
	return wait
}

func secondsToMs(raw string) int64 {
	if strings.ContainsAny(raw, "_xXpP") {
		return 0
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if errors.Is(err, strconv.ErrRange) && f > 0 {
		return math.MaxInt64
	}
	if err != nil || f <= 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	ms := math.Ceil(f * 1000)
	if ms >= 1<<63 {
		return math.MaxInt64
	}
	return int64(ms)
}
