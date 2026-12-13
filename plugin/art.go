//go:build wasip1

package main

import (
	"errors"
	"strings"
	"time"

	"atrophy/navirpc/internal/art"
	"atrophy/navirpc/internal/discord"
	"github.com/navidrome/navidrome/plugins/pdk/go/host"
)

func fetchArt(method, endpoint string) (art.Reply, error) {
	userAgent := discord.UserAgent
	if strings.HasPrefix(endpoint, "https://musicbrainz.org/") {
		userAgent = "navirpc/0.0.1 ( https://github.com/Atrophy-Zero )"
	}
	resp, err := host.HTTPSend(host.HTTPRequest{
		Method: method, URL: endpoint, NoFollowRedirects: true, TimeoutMs: 5000,
		Headers: map[string]string{"User-Agent": userAgent},
	})
	at := time.Now()
	if err != nil {
		return art.Reply{}, errors.New("catalog request failed")
	}
	// the host already buffered this, drop the body but keep the backoff
	if len(resp.Body) > 256<<10 {
		resp.Body = nil
	}
	headers := make(map[string]string, len(resp.Headers))
	for name, value := range resp.Headers {
		headers[strings.ToLower(name)] = value
	}
	return art.Reply{Status: int(resp.StatusCode), Body: resp.Body, Headers: headers, At: at}, nil
}
