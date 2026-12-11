package auth

import (
	"encoding/json"
	"strings"
)

type Binding struct {
	Seed, ClientID, Config string
}

func (b Binding) Matches(s Stored) bool {
	return b.Seed == s.Seed && b.ClientID == s.ClientID
}

type Bindings struct {
	Active  map[string]Binding
	Members map[string]bool
	// broken tokens still belong to configured users, unreadable names make even membership unsafe to sweep
	Complete bool
}

func ParseBindings(raw, defaultClientID string) Bindings {
	out := Bindings{Active: map[string]Binding{}, Members: map[string]bool{}}
	var rows []json.RawMessage
	if json.Unmarshal([]byte(raw), &rows) != nil || rows == nil {
		return out
	}

	out.Complete = true
	for _, row := range rows {
		var fields map[string]json.RawMessage
		var user string
		if json.Unmarshal(row, &fields) != nil ||
			json.Unmarshal(fields["username"], &user) != nil || strings.TrimSpace(user) == "" {
			out.Complete = false
			continue
		}
		if out.Members[user] {
			delete(out.Active, user)
			continue
		}
		out.Members[user] = true

		var token string
		if json.Unmarshal(fields["token"], &token) != nil {
			continue
		}
		seed, clientID := parseSeed(token, defaultClientID)
		if seed == "" {
			continue
		}
		var config string
		if raw := fields["config"]; raw != nil && json.Unmarshal(raw, &config) != nil {
			config = ""
		}
		out.Active[user] = Binding{Seed: seed, ClientID: clientID, Config: config}
	}
	return out
}

func parseSeed(token, defaultClientID string) (string, string) {
	switch trimmed := strings.TrimSpace(token); {
	case trimmed == "":
		return "", ""
	case strings.HasPrefix(trimmed, "{"), strings.HasPrefix(trimmed, "["):
		var blob struct {
			Token    string          `json:"token"`
			ClientID json.RawMessage `json:"client_id"`
		}
		if json.Unmarshal([]byte(trimmed), &blob) != nil || strings.TrimSpace(blob.Token) == "" {
			return "", ""
		}
		if blob.ClientID != nil {
			var id *string
			if json.Unmarshal(blob.ClientID, &id) != nil || id == nil {
				return "", ""
			}
			if *id != "" {
				if strings.TrimSpace(*id) == "" {
					return "", ""
				}
				return blob.Token, *id
			}
		}
		return blob.Token, defaultClientID
	default:
		return token, defaultClientID
	}
}
