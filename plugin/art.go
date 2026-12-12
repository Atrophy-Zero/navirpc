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
	resp, err := host.HTTPSend(host.HTTPRequest{
		Method: method, URL: endpoint, NoFollowRedirects: true, TimeoutMs: 5000,
		Headers: map[string]string{"User-Agent": discord.UserAgent},
	})
	at := time.Now()
	if err != nil {
		return art.Reply{}, errors.New("catalog request failed")
	}
	// the host already buffered this, dont hand a 10 MiB reply to the catalog decoder
	if len(resp.Body) > 256<<10 {
		return art.Reply{}, errors.New("catalog response too large")
	}
	headers := make(map[string]string, len(resp.Headers))
	for name, value := range resp.Headers {
		headers[strings.ToLower(name)] = value
	}
	return art.Reply{Status: int(resp.StatusCode), Body: resp.Body, Headers: headers, At: at}, nil
}
